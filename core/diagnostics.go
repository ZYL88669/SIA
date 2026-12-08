package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	diagnosticLogLimit      = 120
	diagnosticSwitchReserve = 24
	diagnosticMessageLimit  = 320
	diagnosticStreamLineMax = 4096
	diagnosticCoreBurst     = 12
	diagnosticCoreRefill    = 500 * time.Millisecond
)

type diagnosticLevel string

const (
	diagnosticSwitch diagnosticLevel = "switch"
	diagnosticRun    diagnosticLevel = "run"
	diagnosticDetail diagnosticLevel = "detail"
)

type diagnosticEntry struct {
	line  string
	level diagnosticLevel
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;]*m`)
var singLogPrefix = regexp.MustCompile(`^(?:TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL|PANIC)\[\d+\]\s+`)
var singContextPrefix = regexp.MustCompile(`^\[([0-9]+)\s+[^]]+\]\s+`)
var singSenderPrefix = regexp.MustCompile(`^([a-z][a-zA-Z0-9_.-]*(?:/[a-zA-Z0-9_.-]+)?(?:\[[^]\r\n]{1,100}\])?|connection|router):\s+`)

type diagnosticLogger struct {
	mu             sync.Mutex
	now            func() time.Time
	systemOutput   io.Writer
	logs           []diagnosticEntry
	coreTokens     float64
	coreUpdated    time.Time
	coreDropped    int
	coreLastNotice time.Time
}

func (d *diagnosticLogger) enableSystem(output io.Writer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.systemOutput = output
}

func (d *diagnosticLogger) note(message string) {
	d.add(message, diagnosticRun)
}

func (d *diagnosticLogger) noteSwitch(message string) {
	d.add(message, diagnosticSwitch)
}

func (d *diagnosticLogger) noteCore(message string) {
	d.add(message, diagnosticDetail)
}

func (d *diagnosticLogger) add(message string, level diagnosticLevel) {
	message = boundedLogMessage(message)
	if message == "" {
		return
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if level == diagnosticDetail && !d.allowCoreLocked(now) {
		return
	}
	d.appendLocked(now, message, level)
}

func (d *diagnosticLogger) allowCoreLocked(now time.Time) bool {
	if d.now != nil {
		now = d.now()
	}
	if d.coreUpdated.IsZero() {
		d.coreTokens = diagnosticCoreBurst
	} else if elapsed := now.Sub(d.coreUpdated); elapsed > 0 {
		d.coreTokens += float64(elapsed) / float64(diagnosticCoreRefill)
		if d.coreTokens > diagnosticCoreBurst {
			d.coreTokens = diagnosticCoreBurst
		}
	}
	d.coreUpdated = now
	if d.coreTokens >= 1 {
		d.coreTokens--
		return true
	}
	d.coreDropped++
	if d.coreLastNotice.IsZero() || now.Sub(d.coreLastNotice) >= 10*time.Second {
		d.appendLocked(now, fmt.Sprintf("核心日志频繁，已省略 %d 条", d.coreDropped), diagnosticRun)
		d.coreDropped = 0
		d.coreLastNotice = now
	}
	return false
}

func (d *diagnosticLogger) appendLocked(now time.Time, message string, level diagnosticLevel) {
	line := now.Format("15:04:05") + "  " + message
	if len(d.logs) == diagnosticLogLimit {
		oldest := 0
		if level != diagnosticSwitch && d.logs[0].level == diagnosticSwitch {
			// Keep recent switch events in the same bounded buffer during connection bursts.
			switchCount, firstOther := 0, len(d.logs)
			for index, entry := range d.logs {
				if entry.level == diagnosticSwitch {
					switchCount++
				} else if firstOther == len(d.logs) {
					firstOther = index
				}
			}
			if switchCount <= diagnosticSwitchReserve {
				oldest = firstOther
			}
		}
		copy(d.logs[oldest:], d.logs[oldest+1:])
		d.logs = d.logs[:diagnosticLogLimit-1]
	}
	d.logs = append(d.logs, diagnosticEntry{line: line, level: level})
	if d.systemOutput != nil {
		_, _ = fmt.Fprintf(d.systemOutput, "SIA: %s\n", message)
	}
}

func (d *diagnosticLogger) snapshot() []string {
	lines, _ := d.snapshotWithLevels()
	return lines
}

func (d *diagnosticLogger) snapshotWithLevels() ([]string, []diagnosticLevel) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.logs) == 0 {
		return nil, nil
	}
	lines := make([]string, len(d.logs))
	levels := make([]diagnosticLevel, len(d.logs))
	for index, entry := range d.logs {
		lines[index], levels[index] = entry.line, entry.level
	}
	return lines, levels
}

func (d *diagnosticLogger) clear() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.logs = nil
}

func boundedLogMessage(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	if message == "" {
		return ""
	}
	runes := []rune(message)
	if len(runes) > diagnosticMessageLimit {
		runes = append(runes[:diagnosticMessageLimit-1], '…')
	}
	return string(runes)
}

func safeFailureMessage(err error) string {
	if err == nil {
		return "未知错误"
	}
	message := boundedLogMessage(err.Error())
	if message == "" || strings.Contains(message, "://") || strings.Contains(message, "@") ||
		containsLongToken(message) {
		return "请查看页面提示并重试"
	}
	return message
}

func containsLongToken(message string) bool {
	run := 0
	for _, character := range message {
		if unicode.IsLetter(character) || unicode.IsDigit(character) {
			run++
			if run >= 32 {
				return true
			}
			continue
		}
		run = 0
	}
	return false
}

func managementActionLabel(action string) string {
	switch action {
	case "start":
		return "启动代理"
	case "stop":
		return "停止代理"
	case "clear-logs":
		return "清空运行日志"
	case "engine":
		return "切换代理核心"
	case "mode":
		return "切换连接模式"
	case "subscription":
		return "更新订阅"
	case "subscription-add":
		return "添加订阅"
	case "subscription-edit":
		return "编辑订阅"
	case "subscription-delete":
		return "删除订阅"
	case "subscription-update":
		return "更新单条订阅"
	case "subscription-update-all":
		return "更新全部订阅"
	case "subscription-cancel":
		return "取消订阅更新"
	case "select":
		return "选择节点"
	case "rule-add":
		return "添加规则"
	case "rule-edit":
		return "编辑规则"
	case "rule-delete":
		return "删除规则"
	case "lan":
		return "保存局域网转发"
	case "system":
		return "保存系统代理"
	case "failover":
		return "保存自动切换设置"
	case "batch-start":
		return "开始批量测速"
	case "batch-cancel":
		return "取消批量测速"
	default:
		return "保存设置"
	}
}

func (s *supervisor) noteOperationFailure(action string, err error) {
	if !supportsFullDashboard(s.files.platform) {
		return
	}
	message := "操作失败 · " + managementActionLabel(action) + " · " + safeFailureMessage(err)
	switch action {
	case "start", "stop", "lan", "system", "failover":
		s.diagnostics.noteSwitch(message)
	default:
		s.diagnostics.note(message)
	}
}

func (s *supervisor) noteOpenWrt(message string) {
	if s.files.platform == "openwrt" {
		s.diagnostics.note(message)
	}
}

func routerRuleSummary(p Profile, lan string) string {
	scope := "指定 IP"
	detail := "IPv4 TCP"
	if p.LANScope == "all" {
		scope = "所有设备"
	} else if clients, err := parseClients(p.Clients); err == nil && len(clients) > 0 {
		detail += "（" + strings.Join(clients, ", ") + "）"
	}
	interfaceName := "未知"
	if safeIfName.MatchString(lan) {
		interfaceName = lan
	}
	return "OpenWrt 转发规则已应用 · " + scope + " · 接口 " + interfaceName +
		" · " + detail + " · DNS IPv4/IPv6 TCP/UDP"
}

func openWrtRuleSummary(p Profile) string {
	lan, _ := routerLAN()
	return routerRuleSummary(p, lan)
}

type coreLogContext struct {
	engine string
	groups map[string]bool
	nodes  map[string]string
}

func newCoreLogContext(p Profile) coreLogContext {
	groups := make(map[string]bool, len(routingGroups))
	for _, group := range routingGroups {
		groups[group] = true
	}
	nodes := make(map[string]string, len(p.Nodes))
	for _, node := range p.Nodes {
		if safeNodeLabel(node.Name) {
			nodes[node.ID] = node.Name
		}
	}
	return coreLogContext{engine: p.Engine, groups: groups, nodes: nodes}
}

func safeNodeLabel(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 || strings.Contains(name, "://") ||
		strings.ContainsAny(name, "/\\?#@<>\r\n\x00") {
		return false
	}
	return !containsLongToken(name)
}

func (c coreLogContext) routeLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if value == "DIRECT" {
		return "直连"
	}
	if value == rejectOutbound {
		return "拒绝"
	}
	if c.groups[value] {
		return value
	}
	if name, ok := c.nodes[value]; ok {
		return name
	}
	if open := strings.IndexByte(value, '['); open > 0 && strings.HasSuffix(value, "]") {
		group, node := value[:open], value[open+1:len(value)-1]
		groupLabel := c.routeLabel(group)
		nodeLabel := c.routeLabel(node)
		if groupLabel != "" && nodeLabel != "" && groupLabel != nodeLabel {
			return groupLabel + " → " + nodeLabel
		}
		if groupLabel != "" {
			return groupLabel
		}
	}
	return ""
}

func (s *supervisor) attachCoreLogs(cmd *exec.Cmd, p Profile) func() {
	if !supportsFullDashboard(s.files.platform) {
		return func() {}
	}
	parser := &coreLogParser{context: newCoreLogContext(p), sink: s.diagnostics.noteCore}
	stdoutReader, stdoutWriter := io.Pipe()
	stderrReader, stderrWriter := io.Pipe()
	cmd.Stdout, cmd.Stderr = stdoutWriter, stderrWriter
	var readers sync.WaitGroup
	readers.Add(2)
	read := func(reader *io.PipeReader) {
		defer readers.Done()
		defer reader.Close()
		streamDiagnosticLines(reader, func(line string) {
			parser.handle(line)
		}, func() {
			s.diagnostics.noteCore(boundedLogMessage(p.Engine + " 核心日志行过长，已丢弃"))
		})
	}
	go read(stdoutReader)
	go read(stderrReader)
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = stdoutWriter.Close()
			_ = stderrWriter.Close()
			readers.Wait()
		})
	}
}

func streamDiagnosticLines(reader io.Reader, emit func(string), overflow func()) {
	buffered := bufio.NewReaderSize(reader, diagnosticStreamLineMax)
	line := make([]byte, 0, 512)
	discard := false
	flush := func() {
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		switch {
		case discard:
			if overflow != nil {
				overflow()
			}
		case len(line) > 0:
			emit(string(line))
		}
		line = line[:0]
		discard = false
	}
	appendPart := func(part []byte) {
		if len(part) == 0 || discard {
			return
		}
		remaining := diagnosticStreamLineMax - len(line)
		if len(part) > remaining {
			discard = true
			line = line[:0]
			return
		}
		line = append(line, part...)
	}
	for {
		fragment, err := buffered.ReadSlice('\n')
		complete := err == nil
		if complete {
			fragment = bytes.TrimSuffix(fragment, []byte{'\n'})
			fragment = bytes.TrimSuffix(fragment, []byte{'\r'})
		}
		appendPart(fragment)
		if complete {
			flush()
		}
		switch {
		case err == nil:
			continue
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			flush()
			return
		default:
			flush()
			return
		}
	}
}

type coreLogParser struct {
	mu      sync.Mutex
	context coreLogContext
	flows   map[string]singFlow
	sink    func(string)
}

type singFlow struct {
	source string
	target string
	route  string
}

func (p *coreLogParser) handle(line string) {
	p.mu.Lock()
	message, ok := p.parseLocked(line)
	p.mu.Unlock()
	if ok && message != "" && p.sink != nil {
		p.sink(message)
	}
}

func (p *coreLogParser) parseLocked(line string) (string, bool) {
	line = strings.TrimSpace(ansiEscape.ReplaceAllString(line, ""))
	if line == "" {
		return "", false
	}
	switch p.context.engine {
	case "mihomo":
		return p.parseMihomo(normalizeMihomoMessage(line))
	case "sing-box":
		id, sender, message := normalizeSingMessage(line)
		if message == "" {
			return "", false
		}
		return p.parseSingBox(strings.TrimPrefix(id, "#"), sender, message)
	default:
		return "", false
	}
}

func normalizeMihomoMessage(line string) string {
	if index := strings.Index(line, `msg="`); index >= 0 {
		raw := line[index+len(`msg="`):]
		if end := strings.LastIndex(raw, `"`); end >= 0 {
			if value, err := strconv.Unquote(`"` + raw[:end] + `"`); err == nil {
				return value
			}
		}
	}
	return ""
}

func normalizeSingMessage(line string) (id, sender, message string) {
	line = singLogPrefix.ReplaceAllString(line, "")
	if match := singContextPrefix.FindStringSubmatch(line); match != nil {
		id = match[1]
		line = line[len(match[0]):]
	}
	match := singSenderPrefix.FindStringSubmatch(line)
	if match == nil {
		return id, "", ""
	}
	return id, match[1], strings.TrimSpace(strings.TrimPrefix(line, match[0]))
}

func (p *coreLogParser) parseMihomo(message string) (string, bool) {
	network, body, ok := splitCoreNetwork(message)
	if !ok {
		if strings.HasPrefix(message, "[DNS Server] Exchange ") &&
			strings.Contains(message, " failed: ") {
			query, cause, _ := strings.Cut(strings.TrimPrefix(message, "[DNS Server] Exchange "), " failed: ")
			fields := strings.Fields(query)
			if len(fields) == 0 {
				return "", false
			}
			domain := safeDomain(fields[0])
			if domain == "" {
				return "", false
			}
			return "Mihomo DNS 查询失败 · " + domain + " · " + coreFailureClass(cause), true
		}
		return "", false
	}
	if strings.HasPrefix(body, "dial ") {
		parts := strings.SplitN(body, " --> ", 2)
		if len(parts) != 2 {
			return "", false
		}
		left := strings.Fields(parts[0])
		if len(left) < 3 {
			return "", false
		}
		source := safePrivateSource(left[len(left)-1])
		fields := strings.Fields(parts[1])
		if len(fields) == 0 {
			return "", false
		}
		destination := safeDestination(fields[0])
		if destination == "" {
			return "", false
		}
		route := p.context.routeLabel(left[1])
		causeIndex := strings.Index(parts[1], " error: ")
		if causeIndex < 0 {
			return "", false
		}
		result := "Mihomo " + strings.ToUpper(network) + " 连接失败"
		if source != "" {
			result += " · " + source
		}
		result += " → " + destination
		if route != "" {
			result += " · 出口 " + route
		}
		return result + " · " + coreFailureClass(parts[1][causeIndex+len(" error: "):]), true
	}
	parts := strings.SplitN(body, " --> ", 2)
	if len(parts) != 2 {
		return "", false
	}
	source := safePrivateSource(strings.TrimSpace(parts[0]))
	fields := strings.Fields(parts[1])
	if len(fields) == 0 {
		return "", false
	}
	destination := safeDestination(fields[0])
	if destination == "" {
		return "", false
	}
	route := ""
	for _, marker := range []string{" using ", " doesn't match any rule using "} {
		if index := strings.Index(parts[1], marker); index >= 0 {
			route = p.context.routeLabel(strings.TrimSpace(parts[1][index+len(marker):]))
			break
		}
	}
	result := "Mihomo " + strings.ToUpper(network) + " 连接"
	if source != "" {
		result += " · " + source
	}
	result += " → " + destination
	if route != "" {
		result += " · " + route
	}
	return result, true
}

func splitCoreNetwork(message string) (string, string, bool) {
	if len(message) < 4 || message[0] != '[' {
		return "", "", false
	}
	end := strings.Index(message, "] ")
	if end < 2 {
		return "", "", false
	}
	network := strings.ToLower(message[1:end])
	if network != "tcp" && network != "udp" {
		return "", "", false
	}
	return network, message[end+2:], true
}

func (p *coreLogParser) parseSingBox(id, sender, message string) (string, bool) {
	flow := p.singFlow(id)
	network := "连接"
	if strings.Contains(message, "packet connection") || strings.Contains(message, "packet from") {
		network = "UDP 连接"
	} else if strings.Contains(message, "connection") {
		network = "TCP 连接"
	}
	switch {
	case strings.HasPrefix(message, "inbound connection from "):
		flow.source = safePrivateSource(strings.TrimSpace(strings.TrimPrefix(message, "inbound connection from ")))
		p.storeSingFlow(id, flow)
		return "", false
	case strings.HasPrefix(message, "inbound packet connection from ") || strings.HasPrefix(message, "inbound DNS packet from "):
		value := strings.TrimPrefix(strings.TrimPrefix(message, "inbound packet connection from "), "inbound DNS packet from ")
		flow.source = safePrivateSource(strings.TrimSpace(value))
		p.storeSingFlow(id, flow)
		return "", false
	case strings.HasPrefix(message, "inbound connection to "):
		flow.target = safeDestination(strings.TrimSpace(strings.TrimPrefix(message, "inbound connection to ")))
		p.storeSingFlow(id, flow)
		return "", false
	case strings.HasPrefix(message, "inbound packet connection to "):
		flow.target = safeDestination(strings.TrimSpace(strings.TrimPrefix(message, "inbound packet connection to ")))
		p.storeSingFlow(id, flow)
		return "", false
	case strings.HasPrefix(message, "outbound connection to ") || strings.HasPrefix(message, "outbound packet connection to "):
		value := strings.TrimPrefix(strings.TrimPrefix(message, "outbound connection to "), "outbound packet connection to ")
		flow.target = safeDestination(strings.TrimSpace(value))
		flow.route = p.context.routeLabel(singSenderTag(sender))
		p.storeSingFlow(id, flow)
		if flow.target == "" {
			return "", false
		}
		result := "sing-box " + network
		if flow.source != "" {
			result += " · " + flow.source
		}
		result += " → " + flow.target
		if flow.route != "" {
			result += " · " + flow.route
		}
		return result, true
	case strings.HasPrefix(message, "open connection to "):
		target, route, cause, ok := parseSingOpenError(message)
		if !ok {
			return "", false
		}
		flow.target = target
		if route != "" {
			flow.route = p.context.routeLabel(route)
		}
		result := "sing-box " + network + "失败"
		if flow.source != "" {
			result += " · " + flow.source
		}
		result += " → " + flow.target
		if flow.route != "" {
			result += " · 出口 " + flow.route
		}
		result += " · " + coreFailureClass(cause)
		delete(p.flows, id)
		return result, true
	case strings.HasPrefix(message, "process connection from "):
		value := strings.TrimPrefix(message, "process connection from ")
		sourcePart, cause, hasCause := strings.Cut(value, ": ")
		flow.source = safePrivateSource(strings.TrimSpace(sourcePart))
		if !hasCause {
			return "", false
		}
		p.storeSingFlow(id, flow)
		result := "sing-box " + network + "失败"
		if flow.source != "" {
			result += " · " + flow.source
		}
		if flow.target != "" {
			result += " → " + flow.target
		}
		if flow.route != "" {
			result += " · 出口 " + flow.route
		}
		return result + " · " + coreFailureClass(cause), true
	case strings.HasPrefix(message, "connection upload closed: ") || strings.HasPrefix(message, "connection download closed: "):
		cause := strings.TrimPrefix(strings.TrimPrefix(message, "connection upload closed: "), "connection download closed: ")
		result := "sing-box " + network + "中断"
		if flow.source != "" {
			result += " · " + flow.source
		}
		if flow.target != "" {
			result += " → " + flow.target
		}
		if flow.route != "" {
			result += " · 出口 " + flow.route
		}
		return result + " · " + coreFailureClass(cause), true
	case strings.HasPrefix(message, "exchange failed for "):
		query, cause, ok := strings.Cut(strings.TrimPrefix(message, "exchange failed for "), ": ")
		domain := safeDomain(strings.TrimSuffix(strings.TrimSpace(query), "."))
		if !ok || domain == "" {
			return "", false
		}
		return "sing-box DNS 查询失败 · " + domain + " · " + coreFailureClass(cause), true
	case strings.HasPrefix(message, "lookup failed for "):
		domain, cause, ok := strings.Cut(strings.TrimPrefix(message, "lookup failed for "), ": ")
		domain = safeDomain(strings.TrimSuffix(strings.TrimSpace(domain), "."))
		if !ok || domain == "" {
			return "", false
		}
		return "sing-box DNS 查询失败 · " + domain + " · " + coreFailureClass(cause), true
	default:
		return "", false
	}
}

func parseSingOpenError(message string) (target, route, cause string, ok bool) {
	body := strings.TrimPrefix(message, "open connection to ")
	destination, rest, found := strings.Cut(body, " using ")
	if !found {
		return "", "", "", false
	}
	target = safeDestination(strings.TrimSpace(destination))
	if target == "" {
		return "", "", "", false
	}
	beforeCause, cause, found := strings.Cut(rest, ": ")
	if !found {
		return "", "", "", false
	}
	if sender, tag, hasTag := parseOutboundIdentity(beforeCause); hasTag {
		_ = sender
		route = tag
	}
	return target, route, cause, true
}

func parseOutboundIdentity(value string) (sender, tag string, ok bool) {
	value = strings.TrimSpace(value)
	if len(value) < 12 || !strings.HasPrefix(value, "outbound/") {
		return "", "", false
	}
	open := strings.IndexByte(value, '[')
	if open < 0 || !strings.HasSuffix(value, "]") {
		return "", "", false
	}
	return value[:open], value[open+1 : len(value)-1], true
}

func singSenderTag(sender string) string {
	if !strings.HasPrefix(sender, "outbound/") {
		return ""
	}
	open := strings.IndexByte(sender, '[')
	if open < 0 || !strings.HasSuffix(sender, "]") {
		return ""
	}
	return sender[open+1 : len(sender)-1]
}

func (p *coreLogParser) singFlow(id string) singFlow {
	if p.flows == nil {
		p.flows = make(map[string]singFlow)
	}
	if id == "" {
		return singFlow{}
	}
	return p.flows[id]
}

func (p *coreLogParser) storeSingFlow(id string, flow singFlow) {
	if id == "" {
		return
	}
	if p.flows == nil {
		p.flows = make(map[string]singFlow)
	}
	if len(p.flows) >= 256 {
		clear(p.flows)
	}
	p.flows[id] = flow
}

func safePrivateSource(value string) string {
	address, err := netip.ParseAddrPort(strings.TrimSpace(value))
	if err != nil || (!address.Addr().IsPrivate() && !address.Addr().IsLoopback()) {
		return ""
	}
	return address.String()
}

func safeDestination(value string) string {
	if value == "" || strings.ContainsAny(value, "/\\?#@<>") {
		return ""
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	if !safeHost(host) {
		return ""
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(number))
}

func safeHost(host string) bool {
	if address, err := netip.ParseAddr(host); err == nil {
		return address.String() != ""
	}
	return safeDomain(host) != ""
}

func safeDomain(domain string) string {
	domain = strings.TrimSuffix(strings.TrimSpace(domain), ".")
	if domain == "" || len(domain) > 253 || strings.ContainsAny(domain, "/\\?:#@<>[] \t\r\n\x00") {
		return ""
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len([]rune(label)) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return ""
		}
		for _, character := range label {
			if unicode.IsLetter(character) || unicode.IsDigit(character) || character == '-' || character == '_' {
				continue
			}
			return ""
		}
	}
	return domain
}

func coreFailureClass(cause string) string {
	lower := strings.ToLower(cause)
	switch {
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timed out"):
		return "连接超时"
	case strings.Contains(lower, "connection refused"):
		return "连接被拒绝"
	case strings.Contains(lower, "network is unreachable") || strings.Contains(lower, "no route to host") ||
		strings.Contains(lower, "host is unreachable"):
		return "网络不可达"
	case strings.Contains(lower, "certificate") || strings.Contains(lower, "x509") ||
		strings.Contains(lower, "tls") || strings.Contains(lower, "handshake"):
		return "TLS 握手或证书失败"
	case strings.Contains(lower, "no such host") || strings.Contains(lower, "server misbehaving") ||
		strings.Contains(lower, "dns") || strings.Contains(lower, "not found"):
		return "DNS 解析失败"
	case strings.Contains(lower, "authentication") || strings.Contains(lower, "auth failed") ||
		strings.Contains(lower, "bad record mac") || strings.Contains(lower, "invalid password"):
		return "认证失败"
	case strings.Contains(lower, "connection reset") || strings.Contains(lower, "connection aborted"):
		return "连接被重置"
	case strings.Contains(lower, "broken pipe") || strings.Contains(lower, "unexpected eof") ||
		strings.Contains(lower, "connection closed"):
		return "连接提前关闭"
	default:
		return "网络连接失败"
	}
}

func coreExitSummary(err error) string {
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		if code := exitError.ExitCode(); code >= 0 {
			return "退出码 " + strconv.Itoa(code)
		}
		return "被信号终止"
	}
	if err != nil {
		return "等待进程失败"
	}
	return "正常退出"
}

func writeCleanupDiagnostic(platform string, err error) {
	if platform != "openwrt" {
		return
	}
	message := "清理完成"
	if err != nil {
		message = "清理失败 · " + safeFailureMessage(err)
	}
	_, _ = fmt.Fprintf(os.Stdout, "SIA: %s\n", message)
}
