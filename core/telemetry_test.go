package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTelemetrySnapshotTruncationAndStop(t *testing.T) {
	connections := make([]map[string]any, 105)
	for index := range connections {
		connections[index] = map[string]any{
			"id":    "connection-" + strconv.Itoa(index),
			"start": time.Date(2026, 12, 7, 21, 0, index, 0, time.UTC).Format(time.RFC3339Nano),
			"metadata": map[string]any{
				"network": "tcp", "sourceIP": "192.168.1.20", "sourcePort": "51000",
				"destinationIP": "203.0.113.20", "destinationPort": "443", "host": "api.openai.com",
			},
			"chains": []string{"n-0123456789abcdef0123", "AI 服务"},
			"rule":   "DomainSuffix", "rulePayload": "openai.com",
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/connections" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"uploadTotal": 1024, "downloadTotal": 2048, "connections": connections,
		})
	}))
	defer server.Close()

	s := &supervisor{
		files: engineFiles{localRules: []Rule{{Type: "domain_suffix", Value: "openai.com", Label: "AI 服务", Outbound: "AI 服务"}}},
		profile: Profile{
			Engine: "mihomo", Mode: "rule", Selected: map[string]string{},
			Nodes: []Node{{ID: "n-0123456789abcdef0123", Name: "香港 01"}},
		},
		current: &child{done: make(chan struct{})}, client: server.Client(), coreBaseURL: server.URL,
	}
	reply := s.telemetry(t.Context())
	if !reply.Running || !reply.Traffic.Available {
		t.Fatalf("running telemetry unavailable: %+v", reply)
	}
	if reply.Traffic.ActiveConnections != 105 || len(reply.Connections) != 100 || !reply.ConnectionsTruncated {
		t.Fatalf("unsafe connection batch: active=%d rows=%d truncated=%v",
			reply.Traffic.ActiveConnections, len(reply.Connections), reply.ConnectionsTruncated)
	}
	if reply.Traffic.UploadTotal != 1024 || reply.Traffic.DownloadTotal != 2048 {
		t.Fatalf("unexpected totals: %+v", reply.Traffic)
	}
	first := reply.Connections[0]
	if first.Source != "192.168.1.20:51000" || first.Destination != "api.openai.com:443" {
		t.Fatalf("actual addresses lost: %+v", first)
	}
	if first.ID != "connection-104" || reply.Connections[1].ID != "connection-103" {
		t.Fatalf("connections are not newest-first and stable: %+v", reply.Connections[:2])
	}
	if first.Group != "AI 服务" || first.Exit != "香港 01" || first.Rule != "AI 服务" {
		t.Fatalf("chain mapping lost: %+v", first)
	}
	encoded, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), server.URL) || strings.Contains(string(encoded), corePortString()) {
		t.Fatalf("secret endpoint leaked into telemetry: %s", encoded)
	}

	s.current = nil
	stopped := s.telemetry(t.Context())
	if stopped.Running || stopped.Traffic.Available || stopped.Traffic.ActiveConnections != 0 ||
		stopped.Traffic.UploadRate != 0 || stopped.Traffic.DownloadRate != 0 || len(stopped.Connections) != 0 {
		t.Fatalf("stopped telemetry retained active data: %+v", stopped)
	}
	if stopped.Traffic.UploadTotal != 1024 || stopped.Traffic.DownloadTotal != 2048 {
		t.Fatalf("stopped telemetry lost session totals: %+v", stopped.Traffic)
	}
}

func TestObservedConnectionMapping(t *testing.T) {
	nodes := map[string]string{"n-0123456789abcdef0123": "东京 02"}
	groups := []string{"节点选择", "AI 服务"}
	catalog := []Rule{{Type: "domain_suffix", Value: "chatgpt.com", Label: "AI 服务", Outbound: "AI 服务"}}
	connection := coreConnection{
		ID: "sing-id",
		Metadata: coreConnectionMetadata{
			Network: "tcp", SourceIP: "192.168.1.30", SourcePort: "62100",
			DestinationIP: "203.0.113.9", DestinationPort: "443", Host: "chatgpt.com",
		},
		Chains: []string{"AI 服务", "n-0123456789abcdef0123"},
		Rule:   "domain_suffix=chatgpt.com => route",
	}
	view := connectionView(connection, nodes, groups, catalog)
	if view.Source != "192.168.1.30:62100" || view.Destination != "chatgpt.com:443" ||
		view.Group != "AI 服务" || view.Exit != "东京 02" || view.Rule != "AI 服务" {
		t.Fatalf("unexpected observed mapping: %+v", view)
	}
	direct := connectionView(coreConnection{
		ID: "direct-id", Metadata: coreConnectionMetadata{Network: "udp"},
		Chains: []string{"DIRECT"}, Rule: "Match",
	}, nodes, groups, catalog)
	if direct.Exit != "直连" || direct.Source != missingDisplayValue || direct.Destination != missingDisplayValue {
		t.Fatalf("direct translation or missing values wrong: %+v", direct)
	}
}

func TestConnectionStartSortIsNewestFirstAndStable(t *testing.T) {
	start := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	connections := []coreConnection{
		{ID: "older", Start: start.Format(time.RFC3339Nano)},
		{ID: "same-a", Start: start.Add(time.Second).Format(time.RFC3339Nano)},
		{ID: "missing"},
		{ID: "newest", Start: start.Add(2 * time.Second).Format(time.RFC3339Nano)},
		{ID: "same-b", Start: start.Add(time.Second).Format(time.RFC3339Nano)},
	}
	sortConnectionsByStart(connections)
	got := []string{connections[0].ID, connections[1].ID, connections[2].ID, connections[3].ID, connections[4].ID}
	want := []string{"newest", "same-a", "same-b", "older", "missing"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("connection order = %v, want %v", got, want)
	}
}

func TestTrafficRatesAndNumericParsing(t *testing.T) {
	s := &supervisor{}
	start := time.Unix(100, 0)
	s.recordTrafficLocked(1, 100, 200, start)
	traffic := s.recordTrafficLocked(1, 500, 900, start.Add(2*time.Second))
	if traffic.UploadRate != 200 || traffic.DownloadRate != 350 {
		t.Fatalf("byte rates incorrect: %+v", traffic)
	}
	if value, ok := parseByteCount(json.Number("15")); !ok || value != 15 {
		t.Fatalf("integer byte count rejected: %d %v", value, ok)
	}
	if value, ok := parseByteCount(json.Number("15.9")); !ok || value != 15 {
		t.Fatalf("numeric byte count rejected: %d %v", value, ok)
	}
	if _, ok := parseByteCount(json.Number("-1")); ok {
		t.Fatal("negative byte count accepted")
	}
	if roundedRate(3.44) != 3.4 || roundedRate(3.46) != 3.5 {
		t.Fatal("numeric rates are not rounded as JSON numbers")
	}
}

func TestLinuxResourceParsing(t *testing.T) {
	memory := parseProcessMemory([]byte("Name:\tsia\nVmRSS:\t 2048 kB\n"))
	if memory == nil || *memory != 2*1024*1024 {
		t.Fatalf("core RSS parse failed: %v", memory)
	}
	fields := []string{"R", "0", "0", "0", "0", "0", "0", "0", "0", "0", "0", "120", "80"}
	processTicks, ok := parseProcessCPUTicks([]byte("999 (sia core) " + strings.Join(fields, " ")))
	if !ok || processTicks != 200 {
		t.Fatalf("process CPU parse failed: %d %v", processTicks, ok)
	}
	totalTicks, ok := parseTotalCPUTicks([]byte("cpu  10 20 30 40\ncpu0 1 2 3 4\n"))
	if !ok || totalTicks != 100 {
		t.Fatalf("total CPU parse failed: %d %v", totalTicks, ok)
	}
	load := parseLoadAverage([]byte("0.28 0.19 0.12 1/123 456\n"))
	if load == nil || *load != 0.28 {
		t.Fatalf("load average parse failed: %v", load)
	}
}

func TestCPUTemperaturePrefersCPUAndFallsBackToSoC(t *testing.T) {
	root := t.TempDir()
	writeThermalFixture(t, root, "thermal_zone0", "soc-thermal", "47166")
	writeThermalFixture(t, root, "thermal_zone1", "gpu-thermal", "52000")
	writeThermalFixture(t, root, "thermal_zone2", "cpu-thermal", "43875")
	if value := readCPUTemperature(root); value == nil || *value != 43.875 {
		t.Fatalf("CPU temperature preference failed: %v", value)
	}

	root = t.TempDir()
	writeThermalFixture(t, root, "thermal_zone0", "soc-thermal", "47166")
	writeThermalFixture(t, root, "thermal_zone1", "nvme", "61000")
	writeThermalFixture(t, root, "thermal_zone2", "gpu-thermal", "50000")
	if value := readCPUTemperature(root); value == nil || *value != 47.166 {
		t.Fatalf("NanoPi R28S SoC fallback failed: %v", value)
	}
}

func TestCPUTemperatureReadsSysfsStyleZoneSymlinks(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "type"), []byte("soc-thermal\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "temp"), []byte("47166\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "thermal_zone0")); err != nil {
		t.Skipf("symlink fixture unavailable: %v", err)
	}
	if value := readCPUTemperature(root); value == nil || *value != 47.166 {
		t.Fatalf("sysfs-style thermal symlink failed: %v", value)
	}
}

func TestCPUTemperatureIgnoresUnrelatedAndInvalidZones(t *testing.T) {
	root := t.TempDir()
	writeThermalFixture(t, root, "thermal_zone0", "gpu-thermal", "52000")
	writeThermalFixture(t, root, "thermal_zone1", "nvme", "61000")
	writeThermalFixture(t, root, "thermal_zone2", "unknown", "45000")
	if value := readCPUTemperature(root); value != nil {
		t.Fatalf("unrelated thermal zone was selected: %v", value)
	}

	writeThermalFixture(t, root, "thermal_zone3", "cpu-thermal", "not-a-number")
	writeThermalFixture(t, root, "thermal_zone4", "soc-thermal", "250001")
	if value := readCPUTemperature(root); value != nil {
		t.Fatalf("invalid thermal reading was selected: %v", value)
	}

	writeThermalFixture(t, root, "thermal_zone5", "cpu-thermal", "broken")
	writeThermalFixture(t, root, "thermal_zone6", "soc-thermal", "46250")
	if value := readCPUTemperature(root); value == nil || *value != 46.25 {
		t.Fatalf("valid SoC fallback after invalid CPU failed: %v", value)
	}
}

func TestCPUTemperatureExplicitSoCLabelsIgnoreGPUNVMe(t *testing.T) {
	for _, kind := range []string{
		"soc-thermal", "soc_thermal", "soc", "soc-temp",
		"soc0", "soc1-thermal", "soc-thermal0", "soc_thermal_1", "soc-temp2",
	} {
		if !isSoCThermalKind(kind) {
			t.Errorf("valid SoC label rejected: %q", kind)
		}
	}
	for _, kind := range []string{
		"soc-gpu", "gpu-soc-thermal", "soc-nvme", "cpu-thermal", "unknown",
	} {
		if isSoCThermalKind(kind) {
			t.Errorf("non-SoC label accepted: %q", kind)
		}
	}

	root := t.TempDir()
	writeThermalFixture(t, root, "thermal_zone0", "soc-gpu", "99000")
	writeThermalFixture(t, root, "thermal_zone1", "soc-nvme", "88000")
	writeThermalFixture(t, root, "thermal_zone2", "soc_thermal_1", "47166")
	if value := readCPUTemperature(root); value == nil || *value != 47.166 {
		t.Fatalf("explicit SoC fallback selected the wrong zone: %v", value)
	}
}

func TestCPUTemperatureAcceptsValidNegativeAndRejectsImpossibleValues(t *testing.T) {
	root := t.TempDir()
	writeThermalFixture(t, root, "thermal_zone0", "soc-thermal", "-12500")
	if value := readCPUTemperature(root); value == nil || *value != -12.5 {
		t.Fatalf("valid negative temperature rejected: %v", value)
	}

	for _, invalid := range []string{"-274000", "250001"} {
		root := t.TempDir()
		writeThermalFixture(t, root, "thermal_zone0", "soc-thermal", invalid)
		if value := readCPUTemperature(root); value != nil {
			t.Errorf("impossible temperature %q accepted: %v", invalid, value)
		}
	}
}

func TestStoppedTelemetryStillReportsTemperature(t *testing.T) {
	root := t.TempDir()
	writeThermalFixture(t, root, "thermal_zone0", "soc-thermal", "47166")
	s := &supervisor{resources: coreResourceSampler{thermalRoot: root}}
	reply := s.telemetry(t.Context())
	if reply.Running || reply.Resources.CPUTemperatureC == nil ||
		*reply.Resources.CPUTemperatureC != 47.166 {
		t.Fatalf("stopped telemetry temperature failed: %+v", reply)
	}
	encoded, err := json.Marshal(reply.Resources)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"cpu_temperature_c":47.166`) {
		t.Fatalf("temperature JSON missing or malformed: %s", encoded)
	}
}

func writeThermalFixture(t *testing.T, root, zone, kind, temperature string) {
	t.Helper()
	dir := filepath.Join(root, zone)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "type"), []byte(kind+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "temp"), []byte(temperature+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

func corePortString() string {
	return "127.0.0.1:17688"
}
