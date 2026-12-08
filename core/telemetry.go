package main

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	telemetryConnectionLimit = 100
	missingDisplayValue      = "—"
)

type trafficState struct {
	generation    uint64
	sampledAt     time.Time
	uploadTotal   uint64
	downloadTotal uint64
	uploadRate    float64
	downloadRate  float64
	seen          bool
}

type telemetryTraffic struct {
	Available         bool    `json:"available"`
	UploadRate        float64 `json:"upload_rate"`
	DownloadRate      float64 `json:"download_rate"`
	UploadTotal       uint64  `json:"upload_total"`
	DownloadTotal     uint64  `json:"download_total"`
	ActiveConnections int     `json:"active_connections"`
}

type telemetryResources struct {
	MemoryBytes     *uint64  `json:"memory_bytes"`
	CPUPercent      *float64 `json:"cpu_percent"`
	CPUTemperatureC *float64 `json:"cpu_temperature_c"`
	LoadAverage     *float64 `json:"load_average"`
}

type telemetryConnection struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Protocol    string `json:"protocol"`
	Rule        string `json:"rule"`
	Group       string `json:"group"`
	Exit        string `json:"exit"`
}

type telemetryResponse struct {
	Running              bool                  `json:"running"`
	Traffic              telemetryTraffic      `json:"traffic"`
	Resources            telemetryResources    `json:"resources"`
	Connections          []telemetryConnection `json:"connections"`
	ConnectionsTruncated bool                  `json:"connections_truncated"`
}

type coreConnectionMetadata struct {
	Network           string `json:"network"`
	SourceIP          string `json:"sourceIP"`
	DestinationIP     string `json:"destinationIP"`
	SourcePort        string `json:"sourcePort"`
	DestinationPort   string `json:"destinationPort"`
	Host              string `json:"host"`
	RemoteDestination string `json:"remoteDestination"`
}

type coreConnection struct {
	ID          string                 `json:"id"`
	Start       string                 `json:"start"`
	Metadata    coreConnectionMetadata `json:"metadata"`
	Chains      []string               `json:"chains"`
	Rule        string                 `json:"rule"`
	RulePayload string                 `json:"rulePayload"`
}

type coreConnectionsSnapshot struct {
	DownloadTotal json.Number      `json:"downloadTotal"`
	UploadTotal   json.Number      `json:"uploadTotal"`
	Connections   []coreConnection `json:"connections"`
}

func (s *supervisor) coreStartedLocked() {
	s.coreGeneration++
	s.failoverRevision++
	s.cancelBatchLocked()
	s.traffic = trafficState{generation: s.coreGeneration}
}

func (s *supervisor) telemetry(ctx context.Context) telemetryResponse {
	s.telemetryMu.Lock()
	defer s.telemetryMu.Unlock()
	s.mu.Lock()
	running := s.runningLocked()
	generation := s.coreGeneration
	pid := 0
	if running && s.current != nil && s.current.process != nil && s.current.process.Process != nil {
		pid = s.current.process.Process.Pid
	}
	nodes := make(map[string]string, len(s.profile.Nodes))
	for _, node := range s.profile.Nodes {
		nodes[node.ID] = node.Name
	}
	catalog := append([]Rule(nil), s.profile.Custom...)
	if s.profile.Mode == "rule" {
		catalog = append(catalog, s.files.localRules...)
		catalog = append(catalog, s.files.builtInRules...)
	}
	groups := append([]string(nil), routingGroups...)
	if !running {
		result := telemetryResponse{
			Running: false, Traffic: s.trafficViewLocked(false),
			Resources: s.resources.sample(0), Connections: make([]telemetryConnection, 0),
		}
		s.mu.Unlock()
		return result
	}
	s.mu.Unlock()

	sampleContext, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var snapshot coreConnectionsSnapshot
	err := s.coreRequest(sampleContext, http.MethodGet, "/connections", nil, &snapshot)
	resources := s.resources.sample(pid)

	s.mu.Lock()
	if !s.runningLocked() || s.coreGeneration != generation {
		result := telemetryResponse{
			Running: s.runningLocked(), Traffic: s.trafficViewLocked(false),
			Resources:   s.resources.sample(0),
			Connections: make([]telemetryConnection, 0),
		}
		s.mu.Unlock()
		return result
	}
	if err != nil {
		traffic := s.trafficViewLocked(true)
		traffic.Available = false
		traffic.UploadRate = 0
		traffic.DownloadRate = 0
		s.mu.Unlock()
		return telemetryResponse{
			Running: true, Traffic: traffic, Resources: resources,
			Connections: make([]telemetryConnection, 0),
		}
	}

	uploadTotal, uploadOK := parseByteCount(snapshot.UploadTotal)
	downloadTotal, downloadOK := parseByteCount(snapshot.DownloadTotal)
	if !uploadOK || !downloadOK {
		traffic := s.trafficViewLocked(true)
		traffic.Available = false
		traffic.UploadRate = 0
		traffic.DownloadRate = 0
		s.mu.Unlock()
		return telemetryResponse{
			Running: true, Traffic: traffic, Resources: resources,
			Connections: make([]telemetryConnection, 0),
		}
	}
	traffic := s.recordTrafficLocked(generation, uploadTotal, downloadTotal, time.Now())
	traffic.Available = true
	traffic.ActiveConnections = len(snapshot.Connections)
	sortConnectionsByStart(snapshot.Connections)
	rowCount := min(len(snapshot.Connections), telemetryConnectionLimit)
	connections := make([]telemetryConnection, 0, rowCount)
	for index := range rowCount {
		connections = append(connections, connectionView(snapshot.Connections[index], nodes, groups, catalog))
	}
	s.mu.Unlock()
	return telemetryResponse{
		Running: true, Traffic: traffic, Resources: resources, Connections: connections,
		ConnectionsTruncated: len(snapshot.Connections) > telemetryConnectionLimit,
	}
}

func sortConnectionsByStart(connections []coreConnection) {
	sort.SliceStable(connections, func(left, right int) bool {
		leftTime, leftOK := connectionStartTime(connections[left].Start)
		rightTime, rightOK := connectionStartTime(connections[right].Start)
		if leftOK && rightOK {
			return leftTime.After(rightTime)
		}
		return leftOK && !rightOK
	})
}

func connectionStartTime(value string) (time.Time, bool) {
	start, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		start, err = time.Parse(time.RFC3339, strings.TrimSpace(value))
	}
	return start, err == nil
}

func (s *supervisor) trafficViewLocked(active bool) telemetryTraffic {
	traffic := telemetryTraffic{
		UploadTotal: s.traffic.uploadTotal, DownloadTotal: s.traffic.downloadTotal,
	}
	if active {
		traffic.UploadRate = s.traffic.uploadRate
		traffic.DownloadRate = s.traffic.downloadRate
	}
	return traffic
}

func (s *supervisor) recordTrafficLocked(generation, upload, download uint64, now time.Time) telemetryTraffic {
	if s.traffic.generation != generation {
		s.traffic = trafficState{generation: generation}
	}
	uploadRate, downloadRate := 0.0, 0.0
	if s.traffic.seen {
		elapsed := now.Sub(s.traffic.sampledAt).Seconds()
		if elapsed > 0 {
			if upload >= s.traffic.uploadTotal {
				uploadRate = roundedRate(float64(upload-s.traffic.uploadTotal) / elapsed)
			}
			if download >= s.traffic.downloadTotal {
				downloadRate = roundedRate(float64(download-s.traffic.downloadTotal) / elapsed)
			}
		}
	}
	s.traffic.sampledAt = now
	s.traffic.uploadTotal = upload
	s.traffic.downloadTotal = download
	s.traffic.uploadRate = uploadRate
	s.traffic.downloadRate = downloadRate
	s.traffic.seen = true
	return telemetryTraffic{
		Available: true, UploadRate: uploadRate, DownloadRate: downloadRate,
		UploadTotal: upload, DownloadTotal: download,
	}
}

func roundedRate(value float64) float64 {
	return math.Round(value*10) / 10
}

func parseByteCount(number json.Number) (uint64, bool) {
	text := strings.TrimSpace(number.String())
	if text == "" {
		return 0, false
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err == nil {
		return value, true
	}
	floatValue, err := strconv.ParseFloat(text, 64)
	if err != nil || floatValue < 0 || math.IsInf(floatValue, 0) || math.IsNaN(floatValue) {
		return 0, false
	}
	return uint64(floatValue), true
}

func connectionView(connection coreConnection, nodes map[string]string, groups []string, catalog []Rule) telemetryConnection {
	view := telemetryConnection{
		ID:       connection.ID,
		Source:   actualAddress(connection.Metadata.SourceIP, connection.Metadata.SourcePort),
		Protocol: connection.Metadata.Network,
		Rule:     ruleDescription(connection.Rule, connection.RulePayload, catalog),
		Group:    chainGroup(connection.Chains, groups),
		Exit:     chainExit(connection.Chains, nodes, groups),
	}
	destination := connection.Metadata.Host
	if destination == "" {
		destination = connection.Metadata.DestinationIP
	}
	if destination == "" {
		destination = connection.Metadata.RemoteDestination
	}
	view.Destination = actualAddress(destination, connection.Metadata.DestinationPort)
	if view.ID == "" {
		view.ID = missingDisplayValue
	}
	if view.Protocol == "" {
		view.Protocol = missingDisplayValue
	}
	if view.Rule == "" {
		view.Rule = missingDisplayValue
	}
	if view.Group == "" {
		view.Group = missingDisplayValue
	}
	if view.Exit == "" {
		view.Exit = missingDisplayValue
	}
	return view
}

func actualAddress(host, port string) string {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	port = strings.TrimSpace(port)
	if host == "" {
		return missingDisplayValue
	}
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}

func chainGroup(chains, groups []string) string {
	nodeIndex := -1
	for index, item := range chains {
		if strings.HasPrefix(item, "n-") {
			nodeIndex = index
			break
		}
	}
	match := func(item string) bool {
		for _, group := range groups {
			if item == group {
				return true
			}
		}
		return false
	}
	if nodeIndex >= 0 {
		for index := nodeIndex + 1; index < len(chains); index++ {
			if match(chains[index]) {
				return chains[index]
			}
		}
		for index := nodeIndex - 1; index >= 0; index-- {
			if match(chains[index]) {
				return chains[index]
			}
		}
	}
	for index := len(chains) - 1; index >= 0; index-- {
		if match(chains[index]) {
			return chains[index]
		}
	}
	return ""
}

func chainExit(chains []string, nodes map[string]string, groups []string) string {
	for _, item := range chains {
		if name := nodes[item]; name != "" {
			return name
		}
	}
	for _, item := range chains {
		switch strings.ToUpper(item) {
		case "DIRECT":
			return "直连"
		case rejectOutbound:
			return "拒绝"
		}
	}
	groupSet := make(map[string]bool, len(groups))
	for _, group := range groups {
		groupSet[group] = true
	}
	for index := len(chains) - 1; index >= 0; index-- {
		if chains[index] == "" || groupSet[chains[index]] || strings.HasPrefix(chains[index], "n-") {
			continue
		}
		return chains[index]
	}
	return ""
}

func ruleDescription(rule, payload string, catalog []Rule) string {
	raw := strings.TrimSpace(rule)
	if raw == "" {
		return missingDisplayValue
	}
	normalizedRule := normalizeRuleToken(raw)
	normalizedPayload := normalizeRuleToken(payload)
	for _, candidate := range catalog {
		value := normalizeRuleToken(candidate.Value)
		typeName := normalizeRuleToken(candidate.Type)
		if value == "" {
			continue
		}
		matchedValue := strings.Contains(normalizedRule, value) || strings.Contains(normalizedPayload, value)
		matchedType := strings.Contains(normalizedRule, typeName) || strings.Contains(normalizedPayload, typeName)
		if matchedValue && (matchedType || normalizedPayload == value) {
			if candidate.Label != "" {
				return candidate.Label
			}
			return candidate.Value
		}
	}
	if payload = strings.TrimSpace(payload); payload != "" && !strings.Contains(raw, payload) {
		return raw + " · " + payload
	}
	return raw
}

func normalizeRuleToken(value string) string {
	value = strings.ToLower(value)
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(value)
}

type coreResourceSampler struct {
	mu             sync.Mutex
	pid            int
	thermalRoot    string
	lastSample     time.Time
	lastProcessCPU uint64
	lastTotalCPU   uint64
	lastPercent    *float64
}

func (sampler *coreResourceSampler) sample(pid int) telemetryResources {
	sampler.mu.Lock()
	defer sampler.mu.Unlock()
	now := time.Now()
	load := readLoadAverage()
	temperature := sampler.readCPUTemperature()
	if pid <= 0 {
		sampler.pid = 0
		sampler.lastSample = time.Time{}
		sampler.lastProcessCPU = 0
		sampler.lastTotalCPU = 0
		sampler.lastPercent = nil
		return telemetryResources{CPUTemperatureC: temperature, LoadAverage: load}
	}
	memory := readProcessMemory(pid)
	processCPU, processOK := readProcessCPUTicks(pid)
	totalCPU, totalOK := readTotalCPUTicks()
	if sampler.pid != pid {
		sampler.pid = pid
		sampler.lastSample = time.Time{}
		sampler.lastPercent = nil
	}
	if processOK && totalOK {
		if !sampler.lastSample.IsZero() && processCPU >= sampler.lastProcessCPU && totalCPU > sampler.lastTotalCPU {
			percent := roundedRate(float64(processCPU-sampler.lastProcessCPU) /
				float64(totalCPU-sampler.lastTotalCPU) * 100)
			sampler.lastPercent = &percent
		}
		sampler.lastSample = now
		sampler.lastProcessCPU = processCPU
		sampler.lastTotalCPU = totalCPU
	}
	percent := sampler.lastPercent
	return telemetryResources{
		MemoryBytes: memory, CPUPercent: percent, CPUTemperatureC: temperature, LoadAverage: load,
	}
}

func (sampler *coreResourceSampler) readCPUTemperature() *float64 {
	root := sampler.thermalRoot
	if root == "" {
		root = defaultThermalClassRoot
	}
	if root == "" {
		return nil
	}
	return readCPUTemperature(root)
}

func readCPUTemperature(root string) *float64 {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var cpuValue, socValue *float64
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "thermal_zone") {
			continue
		}
		dir := root + string(os.PathSeparator) + entry.Name()
		kindRaw, err := os.ReadFile(dir + string(os.PathSeparator) + "type")
		if err != nil {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(string(kindRaw)))
		if strings.Contains(kind, "gpu") || strings.Contains(kind, "nvme") {
			continue
		}
		isCPU := strings.Contains(kind, "cpu") || strings.Contains(kind, "coretemp") ||
			strings.Contains(kind, "pkg-temp") || strings.Contains(kind, "package-temp")
		isSoC := isSoCThermalKind(kind)
		if !isCPU && !isSoC {
			continue
		}
		raw, err := os.ReadFile(dir + string(os.PathSeparator) + "temp")
		if err != nil {
			continue
		}
		value, ok := parseMillidegreeCelsius(raw)
		if !ok {
			continue
		}
		if isCPU && cpuValue == nil {
			cpuValue = &value
		} else if !isCPU && socValue == nil {
			socValue = &value
		}
	}
	if cpuValue != nil {
		return cpuValue
	}
	return socValue
}

func isSoCThermalKind(kind string) bool {
	kind = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(kind)), "_", "-")
	if strings.Contains(kind, "gpu") || strings.Contains(kind, "nvme") {
		return false
	}
	parts := strings.FieldsFunc(kind, func(character rune) bool {
		return character == '-' || character == '/' || character == ':' || character == ' '
	})
	if len(parts) == 0 || strings.TrimRightFunc(parts[0], func(character rune) bool {
		return character >= '0' && character <= '9'
	}) != "soc" {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	label := strings.Join(parts[1:], "-")
	label = strings.Trim(label, "-")
	label = strings.TrimRightFunc(label, func(character rune) bool {
		return character >= '0' && character <= '9'
	})
	label = strings.Trim(label, "-")
	return label == "" || label == "thermal" || label == "temp"
}

func parseMillidegreeCelsius(raw []byte) (float64, bool) {
	millidegrees, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || millidegrees < -273150 || millidegrees > 200000 {
		return 0, false
	}
	return float64(millidegrees) / 1000, true
}

func parseProcessMemory(raw []byte) *uint64 {
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil
		}
		kilobytes, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil
		}
		bytes := kilobytes * 1024
		return &bytes
	}
	return nil
}

func parseProcessCPUTicks(raw []byte) (uint64, bool) {
	line := string(raw)
	end := strings.LastIndex(line, ")")
	if end < 0 || end+2 >= len(line) {
		return 0, false
	}
	fields := strings.Fields(line[end+2:])
	if len(fields) < 13 {
		return 0, false
	}
	user, err1 := strconv.ParseUint(fields[11], 10, 64)
	system, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return user + system, true
}

func parseTotalCPUTicks(raw []byte) (uint64, bool) {
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		var total uint64
		for _, field := range strings.Fields(line)[1:] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err == nil {
				total += value
			}
		}
		return total, total > 0
	}
	return 0, false
}

func parseLoadAverage(raw []byte) *float64 {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return nil
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
		return nil
	}
	return &value
}
