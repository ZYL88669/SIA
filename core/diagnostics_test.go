package main

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDiagnosticLevelsKeepSwitchEventsDuringConnectionBursts(t *testing.T) {
	clock := time.Now()
	logger := diagnosticLogger{now: func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}}
	logger.noteSwitch("代理已启动")
	logger.note("订阅已更新")
	logger.noteCore("Mihomo TCP 连接")
	lines, levels := logger.snapshotWithLevels()
	if len(lines) != 3 || len(levels) != 3 || levels[0] != diagnosticSwitch || levels[1] != diagnosticRun || levels[2] != diagnosticDetail {
		t.Fatalf("log lines and levels do not match: %v %v", lines, levels)
	}
	for index := range diagnosticLogLimit * 3 {
		logger.noteCore("Mihomo TCP 连接 " + strconv.Itoa(index))
	}
	lines, levels = logger.snapshotWithLevels()
	if len(lines) != diagnosticLogLimit || len(levels) != len(lines) ||
		levels[0] != diagnosticSwitch || !strings.HasSuffix(lines[0], "代理已启动") || levels[len(levels)-1] != diagnosticDetail {
		t.Fatalf("switch retention or log limit failed: %d %v", len(lines), levels)
	}
	logger.clear()
	lines, levels = logger.snapshotWithLevels()
	if len(lines) != 0 || len(levels) != 0 {
		t.Fatalf("clearing logs left levels behind: %v %v", lines, levels)
	}
}

func diagnosticTestProfile(engine string) Profile {
	return Profile{
		Engine: engine, Mode: "rule", LAN: true, LANScope: "all", Selected: map[string]string{},
		Nodes: []Node{{ID: "n-0123456789abcdef0123", Name: "东京 02"}},
	}
}

func collectCoreLogs(engine string, lines ...string) string {
	parser := &coreLogParser{context: newCoreLogContext(diagnosticTestProfile(engine))}
	var output []string
	parser.sink = func(message string) {
		output = append(output, message)
	}
	for _, line := range lines {
		parser.handle(line)
	}
	return strings.Join(output, "\n")
}

func TestMihomoCoreLogWhitelistAndErrors(t *testing.T) {
	output := collectCoreLogs("mihomo",
		`time="2026-12-07T15:52:58+08:00" level=info msg="[TCP] 192.168.1.20:51000 --> chatgpt.com:443 match DomainSuffix(chatgpt.com) using 节点选择[n-0123456789abcdef0123]"`,
		`time="2026-12-07T15:54:00+08:00" level=warning msg="[TCP] dial 节点选择 (match Match/) 192.168.1.20:51001 --> chatgpt.com:443 error: 127.0.0.1:1 connect error: dial tcp 127.0.0.1:1: connect: connection refused https://user:pass@secret.test/path?token=do-not-leak"`,
		`time="2026-12-07T15:54:00+08:00" level=debug msg="[DNS Server] Exchange chatgpt.com. IN A failed: context deadline exceeded https://user:pass@secret.test/path?token=do-not-leak"`,
		`time="2026-12-07T15:54:00+08:00" level=info msg="subscription https://user:pass@secret.test/path?token=do-not-leak"`,
		`time="2026-12-07T15:54:00+08:00" level=info msg="[TCP] 192.168.1.20:51002 --> https://user:pass@secret.test/path:443 using DIRECT"`,
	)
	for _, expected := range []string{
		"Mihomo TCP 连接 · 192.168.1.20:51000 → chatgpt.com:443 · 节点选择 → 东京 02",
		"Mihomo TCP 连接失败 · 192.168.1.20:51001 → chatgpt.com:443 · 出口 节点选择 · 连接被拒绝",
		"Mihomo DNS 查询失败 · chatgpt.com · 连接超时",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("missing curated event %q in:\n%s", expected, output)
		}
	}
	for _, secret := range []string{"user:pass", "do-not-leak", "subscription", "secret.test", "127.0.0.1:1 connect"} {
		if strings.Contains(output, secret) {
			t.Fatalf("untrusted core content %q leaked:\n%s", secret, output)
		}
	}
}

func TestCoreRouteDoesNotExposeUnsafeNodeLabels(t *testing.T) {
	profile := diagnosticTestProfile("mihomo")
	profile.Nodes[0].Name = "https://user:pass@secret.test/path?token=do-not-leak"
	context := newCoreLogContext(profile)
	label := context.routeLabel("节点选择[n-0123456789abcdef0123]")
	if label != "节点选择" {
		t.Fatalf("safe group route was not retained without unsafe node label: %q", label)
	}
	if strings.Contains(label, "secret") || strings.Contains(label, "token") {
		t.Fatalf("unsafe node label leaked: %q", label)
	}
}

func TestSingBoxCoreLogWhitelistAndErrors(t *testing.T) {
	output := collectCoreLogs("sing-box",
		"\x1b[36mINFO\x1b[0m[0000] [\x1b[38;5;81m193570369\x1b[0m 0ms] inbound/mixed[sia-test]: inbound connection from 192.168.1.20:50912",
		"\x1b[36mINFO\x1b[0m[0000] [\x1b[38;5;81m193570369\x1b[0m 4ms] inbound/mixed[sia-test]: inbound connection to chatgpt.com:443",
		"\x1b[36mINFO\x1b[0m[0000] [\x1b[38;5;81m193570369\x1b[0m 5ms] outbound/anytls[n-0123456789abcdef0123]: outbound connection to chatgpt.com:443",
		"\x1b[31mERROR\x1b[0m[0000] [\x1b[38;5;81m193570369\x1b[0m 6ms] connection: open connection to chatgpt.com:443 using outbound/anytls[n-0123456789abcdef0123]: dial tcp 127.0.0.1:1: connect: connection refused https://user:pass@secret.test/path?token=do-not-leak",
		"\x1b[31mERROR\x1b[0m[0000] dns: exchange failed for chatgpt.com.: context deadline exceeded https://user:pass@secret.test/path?token=do-not-leak",
		"\x1b[36mINFO\x1b[0m[0000] subscription: https://user:pass@secret.test/path?token=do-not-leak",
	)
	for _, expected := range []string{
		"sing-box TCP 连接 · 192.168.1.20:50912 → chatgpt.com:443 · 东京 02",
		"sing-box TCP 连接失败 · 192.168.1.20:50912 → chatgpt.com:443 · 出口 东京 02 · 连接被拒绝",
		"sing-box DNS 查询失败 · chatgpt.com · 连接超时",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("missing curated event %q in:\n%s", expected, output)
		}
	}
	for _, secret := range []string{"user:pass", "do-not-leak", "subscription", "secret.test", "127.0.0.1:1"} {
		if strings.Contains(output, secret) {
			t.Fatalf("untrusted core content %q leaked:\n%s", secret, output)
		}
	}
}

func TestCoreLogStreamLinesPartialAndOversized(t *testing.T) {
	var lines []string
	overflow := 0
	streamDiagnosticLines(&singleByteReader{data: []byte("first\r\nsecond\npartial")}, func(line string) {
		lines = append(lines, line)
	}, func() {
		overflow++
	})
	if got := strings.Join(lines, "|"); got != "first|second|partial" {
		t.Fatalf("stream split mismatch: %q", got)
	}
	if overflow != 0 {
		t.Fatalf("unexpected overflow count: %d", overflow)
	}
	lines = nil
	streamDiagnosticLines(strings.NewReader(strings.Repeat("a", diagnosticStreamLineMax-1)+"\r\nok"), func(line string) {
		lines = append(lines, line)
	}, nil)
	if len(lines) != 2 || strings.HasSuffix(lines[0], "\r") || lines[1] != "ok" {
		t.Fatalf("buffer-boundary CRLF was not split correctly: %#v", lines)
	}

	lines = nil
	streamDiagnosticLines(strings.NewReader(strings.Repeat("secret-token", 1000)+"\nok"), func(line string) {
		lines = append(lines, line)
	}, func() {
		overflow++
	})
	if got := strings.Join(lines, "|"); got != "ok" {
		t.Fatalf("oversized line was not discarded safely: %q", got)
	}
	if overflow != 1 {
		t.Fatalf("oversized line overflow count: %d", overflow)
	}
}

type singleByteReader struct {
	data []byte
}

func (r *singleByteReader) Read(target []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	target[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}

func TestAttachCoreLogsConsumesStdoutAndStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	p := diagnosticTestProfile("mihomo")
	s := &supervisor{files: engineFiles{platform: "openwrt"}}
	cmd := exec.Command("sh", "-c",
		`printf '%s\n' 'time="2026-12-07T15:52:58+08:00" level=info msg="[TCP] 192.168.1.20:51000 --> chatgpt.com:443 using DIRECT"'; `+
			`printf '%s' 'time="2026-12-07T15:52:59+08:00" level=warning msg="[TCP] dial 节点选择 192.168.1.20:51001 --> chatgpt.com:443 error: context deadline exceeded"' >&2`)
	finish := s.attachCoreLogs(cmd, p)
	if err := cmd.Run(); err != nil {
		finish()
		t.Fatal(err)
	}
	finish()
	logs := strings.Join(s.diagnostics.snapshot(), "\n")
	if !strings.Contains(logs, "Mihomo TCP 连接 · 192.168.1.20:51000 → chatgpt.com:443 · 直连") ||
		!strings.Contains(logs, "Mihomo TCP 连接失败 · 192.168.1.20:51001 → chatgpt.com:443 · 出口 节点选择 · 连接超时") {
		t.Fatalf("stdout/stderr were not both curated and flushed:\n%s", logs)
	}
}

func TestDiagnosticBufferLimitFormattingAndRateLimit(t *testing.T) {
	var system bytes.Buffer
	var logger diagnosticLogger
	logger.enableSystem(&system)
	for index := 0; index < diagnosticLogLimit+10; index++ {
		logger.note("消息 " + strconv.Itoa(index))
	}
	logs := logger.snapshot()
	if len(logs) != diagnosticLogLimit {
		t.Fatalf("log limit is %d, want %d", len(logs), diagnosticLogLimit)
	}
	if !regexp.MustCompile(`^\d{2}:\d{2}:\d{2}  `).MatchString(logs[0]) {
		t.Fatalf("page log format changed: %q", logs[0])
	}
	if !strings.HasSuffix(logs[0], "消息 10") || !strings.HasSuffix(logs[len(logs)-1], "消息 129") {
		t.Fatalf("oldest or newest messages were not retained: %q %q", logs[0], logs[len(logs)-1])
	}
	if !strings.Contains(system.String(), "SIA: 消息 129\n") {
		t.Fatalf("procd event prefix missing: %q", system.String())
	}
	logger.clear()
	if len(logger.snapshot()) != 0 {
		t.Fatal("clear did not empty the page buffer")
	}

	var limited diagnosticLogger
	for index := 0; index < 60; index++ {
		limited.noteCore("核心事件")
	}
	limitedLogs := limited.snapshot()
	if len(limitedLogs) > diagnosticCoreBurst+1 {
		t.Fatalf("core burst was not rate limited: %d lines", len(limitedLogs))
	}
	if !strings.Contains(strings.Join(limitedLogs, "\n"), "核心日志频繁，已省略") {
		t.Fatalf("rate limit summary missing:\n%s", strings.Join(limitedLogs, "\n"))
	}
	limited.note("管理事件仍可写入")
	limitedLogs = limited.snapshot()
	if !strings.HasSuffix(limitedLogs[len(limitedLogs)-1], "管理事件仍可写入") {
		t.Fatalf("core burst starved a management event:\n%s", strings.Join(limitedLogs, "\n"))
	}
	long := boundedLogMessage(strings.Repeat("界", diagnosticMessageLimit+20))
	if len([]rune(long)) != diagnosticMessageLimit || !strings.HasSuffix(long, "…") {
		t.Fatalf("message length was not bounded: %d", len([]rune(long)))
	}
}

func TestCoreExitClassification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	err := exec.Command("sh", "-c", "exit 7").Run()
	if summary := coreExitSummary(err); summary != "退出码 7" {
		t.Fatalf("exit code classification = %q", summary)
	}
	if summary := coreExitSummary(nil); summary != "正常退出" {
		t.Fatalf("normal exit classification = %q", summary)
	}
}

func TestManagementFailureRouterConflictAndSummary(t *testing.T) {
	s := &supervisor{files: engineFiles{platform: "openwrt"}}
	var system bytes.Buffer
	s.diagnostics.enableSystem(&system)
	s.noteOperationFailure("start", errors.New("检测到其他路由代理规则。请停用其透明代理后重试"))
	s.noteOperationFailure("subscription", errors.New("https://user:pass@secret.test/path?token=do-not-leak"))
	logs := strings.Join(s.diagnostics.snapshot(), "\n")
	if !strings.Contains(logs, "操作失败 · 启动代理 · 检测到其他路由代理规则") {
		t.Fatalf("router conflict action/reason missing:\n%s", logs)
	}
	if strings.Contains(logs, "user:pass") || strings.Contains(logs, "do-not-leak") {
		t.Fatalf("management error leaked URL credentials:\n%s", logs)
	}
	if !strings.Contains(system.String(), "SIA: 操作失败 · 启动代理") {
		t.Fatalf("management failure was not sent to procd output: %q", system.String())
	}

	all := routerRuleSummary(diagnosticTestProfile("mihomo"), "br-lan")
	for _, expected := range []string{"所有设备", "接口 br-lan", "IPv4 TCP", "DNS IPv4/IPv6 TCP/UDP"} {
		if !strings.Contains(all, expected) {
			t.Fatalf("all-device summary missing %q: %s", expected, all)
		}
	}
	specific := diagnosticTestProfile("sing-box")
	specific.LANScope = "specific"
	specific.Clients = "192.168.50.20, 192.168.50.21"
	specificSummary := routerRuleSummary(specific, "br-lan")
	if !strings.Contains(specificSummary, "指定 IP") || !strings.Contains(specificSummary, "192.168.50.20") {
		t.Fatalf("specific-client summary mismatch: %s", specificSummary)
	}
}
