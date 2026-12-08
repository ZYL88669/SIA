package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type child struct {
	process *exec.Cmd
	done    chan struct{}
}

type supervisor struct {
	mu                   sync.Mutex
	telemetryMu          sync.Mutex
	files                engineFiles
	profile              Profile
	current              *child
	coreReady            bool
	diagnostics          diagnosticLogger
	client               *http.Client
	coreGeneration       uint64
	failoverRevision     uint64
	periodicLastRun      time.Time
	periodicLastSelected string
	coreBaseURL          string
	traffic              trafficState
	batch                *batchRun
	resources            coreResourceSampler
	batchProbe           func(context.Context, string) (int, error)
	failoverProbe        func(context.Context, string) (int, error)
	failoverSave         func(string, Profile) error
	configCheck          func(Profile) (string, error)
	subscriptionTask     *subscriptionTask
	subscriptionFetch    func(context.Context, string) ([]Node, int, error)
	siteProbe            func(context.Context, siteConnectivityTarget) (siteConnectivityResult, error)
	monitorWake          chan struct{}
	coreUpdates          coreUpdateState
}

var secretPattern = regexp.MustCompile("^[0-9a-f]{64}$")

func randomSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func secretFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		key := strings.TrimSpace(string(raw))
		if !secretPattern.MatchString(key) {
			return "", errors.New("本地访问凭据无效")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	key, err := randomSecret()
	if err != nil {
		return "", err
	}
	if err := atomicWrite(path, []byte(key+"\n"), 0600); err != nil {
		return "", err
	}
	return key, nil
}

func (s *supervisor) note(message string) {
	s.diagnostics.note(message)
}

func (s *supervisor) profilePath() string {
	return filepath.Join(s.files.state, "profile.json")
}

func (s *supervisor) runningLocked() bool {
	if s.current == nil {
		return false
	}
	select {
	case <-s.current.done:
		return false
	default:
		return true
	}
}

func (s *supervisor) coreEndpoint() string {
	if s.coreBaseURL != "" {
		return s.coreBaseURL
	}
	return "http://" + listenAddress(corePort)
}

func (f engineFiles) command(ctx context.Context, engine, config string, check bool) *exec.Cmd {
	cmd := exec.CommandContext(ctx, f.executable(engine), f.args(engine, config, check)...)
	cmd.Dir = f.state
	cmd.Env = append(os.Environ(), "SAFE_PATHS="+f.assets+string(os.PathListSeparator)+f.geoDir)
	setupProcess(cmd)
	return cmd
}

func (s *supervisor) check(p Profile) (string, error) {
	if s.configCheck != nil {
		return s.configCheck(p)
	}
	file := filepath.Join(s.files.state, "engine-"+p.Engine+".conf")
	if err := s.checkEngineConfig(context.Background(), s.files, p, file); err != nil {
		return "", err
	}
	return file, nil
}

func (s *supervisor) checkEngineConfig(ctx context.Context, files engineFiles, p Profile, file string) error {
	content, err := files.encode(p)
	if err != nil {
		return err
	}
	if err := atomicWrite(file, content, 0600); err != nil {
		return errors.New("无法保存核心配置")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := files.command(ctx, p.Engine, file, true)
	s.noteOpenWrt("核心配置校验中 · " + p.Engine)
	finishLogs := s.attachCoreLogs(cmd, p)
	if err := cmd.Run(); err != nil {
		finishLogs()
		s.noteOpenWrt("核心配置校验失败 · " + p.Engine + " · " + safeFailureMessage(err))
		return fmt.Errorf("%s 无法加载配置。请检查节点格式和安装文件", p.Engine)
	}
	finishLogs()
	s.noteOpenWrt("核心配置校验通过 · " + p.Engine)
	return nil
}

func (s *supervisor) coreRequest(ctx context.Context, method, path string, data []byte, to any) error {
	req, err := http.NewRequestWithContext(ctx, method, s.coreEndpoint()+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.files.secret)
	if len(data) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("核心返回 HTTP %d", resp.StatusCode)
	}
	if to != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(to)
	}
	return nil
}

func (s *supervisor) ready(ctx context.Context, p Profile) bool {
	var v struct{ Version string }
	if err := s.coreRequest(ctx, http.MethodGet, "/version", nil, &v); err != nil || v.Version == "" {
		return false
	}
	if p.Engine == "mihomo" && p.Mode == "rule" {
		var providers struct {
			Providers map[string]struct{ RuleCount int }
		}
		if err := s.coreRequest(ctx, http.MethodGet, "/providers/rules", nil, &providers); err != nil ||
			providers.Providers["sia-cn-domain"].RuleCount == 0 || providers.Providers["sia-cn-ip"].RuleCount == 0 {
			return false
		}
	}
	conn, err := (&net.Dialer{Timeout: 200 * time.Millisecond}).DialContext(ctx, "tcp4", listenAddress(proxyPort))
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func dnsProbe(ctx context.Context, network string) bool {
	dialer := net.Dialer{Timeout: 300 * time.Millisecond}
	host := "127.0.0.1"
	if strings.HasSuffix(network, "6") {
		host = "::1"
	}
	conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(host, strconv.Itoa(dnsPort)))
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(400 * time.Millisecond))
	query := []byte{
		0x53, 0x49, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x09, 'l', 'o', 'c', 'a', 'l', 'h', 'o', 's', 't', 0x00, 0x00, 0x01, 0x00, 0x01,
	}
	if strings.HasPrefix(network, "tcp") {
		query = append([]byte{0x00, byte(len(query))}, query...)
	}
	if _, err := conn.Write(query); err != nil {
		return false
	}
	response := make([]byte, 512)
	n, err := conn.Read(response)
	if err != nil {
		return false
	}
	if strings.HasPrefix(network, "tcp") && n >= 2 {
		size := int(response[0])<<8 | int(response[1])
		response = response[2:]
		if size < 12 || size > len(response) {
			return false
		}
		n = size
	}
	return n >= 12 && response[0] == 0x53 && response[1] == 0x49 && response[2]&0x80 != 0
}

func (s *supervisor) dnsReady(ctx context.Context) bool {
	return dnsProbe(ctx, "tcp4") && dnsProbe(ctx, "udp4") &&
		dnsProbe(ctx, "tcp6") && dnsProbe(ctx, "udp6")
}

func (s *supervisor) startChecked(p Profile, config string) error {
	if s.runningLocked() {
		return nil
	}
	if p.Mode != "direct" && len(p.Nodes) == 0 {
		return errors.New("请先导入订阅，或切换到直连模式")
	}
	if err := checkPlatform(s.files.platform, p); err != nil {
		return err
	}
	for _, port := range []int{corePort, proxyPort} {
		listener, err := net.Listen("tcp4", listenAddress(port))
		if err != nil {
			return fmt.Errorf("端口 %d 已被占用，请关闭占用该端口的程序", port)
		}
		listener.Close()
	}
	if lanDNSEnabled(s.files.platform, p) {
		address := net.JoinHostPort("::", strconv.Itoa(dnsPort))
		listener, err := net.Listen("tcp", address)
		if err == nil {
			listener.Close()
		}
		packet, packetErr := net.ListenPacket("udp", address)
		if packetErr == nil {
			packet.Close()
		}
		if err != nil || packetErr != nil {
			return fmt.Errorf("DNS 端口 %d 已被占用，请关闭占用该端口的程序", dnsPort)
		}
	}
	cmd := s.files.command(context.Background(), p.Engine, config, false)
	s.coreReady = false
	finishLogs := s.attachCoreLogs(cmd, p)
	if err := cmd.Start(); err != nil {
		finishLogs()
		s.noteOpenWrt("核心进程启动失败 · " + p.Engine + " · " + safeFailureMessage(err))
		return fmt.Errorf("%s 启动失败。请检查安装文件是否完整", p.Engine)
	}
	s.noteOpenWrt("核心进程已启动 · " + p.Engine)
	s.coreStartedLocked()
	c := &child{process: cmd, done: make(chan struct{})}
	s.current = c
	go func() {
		waitErr := cmd.Wait()
		finishLogs()
		close(c.done)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.current == c {
			s.current = nil
			s.coreReady = false
			s.coreGeneration++
			s.failoverRevision++
			s.wakeFailoverMonitor()
			s.cancelBatchLocked()
			if cleanupErr := clearPlatform(s.files.platform, s.files.state); cleanupErr != nil {
				s.noteOpenWrt("核心退出后清理失败 · " + safeFailureMessage(cleanupErr))
			}
			s.diagnostics.noteSwitch("代理核心退出，已停止接管连接")
			s.noteOpenWrt("核心异常退出 · " + p.Engine + " · " + coreExitSummary(waitErr))
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	consecutiveReady := 0
	for {
		if s.ready(ctx, p) && (!lanDNSEnabled(s.files.platform, p) || s.dnsReady(ctx)) {
			consecutiveReady++
		} else {
			consecutiveReady = 0
		}
		if consecutiveReady >= 2 {
			if err := applyPlatform(s.files.platform, s.files.state, p); err != nil {
				_ = s.stop()
				return err
			}
			s.coreReady = true
			s.wakeFailoverMonitor()
			s.noteOpenWrt("核心就绪 · " + p.Engine)
			if s.files.platform == "openwrt" && p.LAN {
				s.noteOpenWrt(openWrtRuleSummary(p))
			}
			s.diagnostics.noteSwitch("代理已启动 · " + p.Engine)
			return nil
		}
		select {
		case <-ctx.Done():
			s.noteOpenWrt("核心就绪超时 · " + p.Engine)
			_ = s.stop()
			return errors.New("等待代理核心启动超时。请检查端口和安装文件")
		case <-c.done:
			s.noteOpenWrt("核心启动后立即退出 · " + p.Engine)
			_ = s.stop()
			return fmt.Errorf("%s 启动后立即退出", p.Engine)
		case <-tick.C:
		}
	}
}

func (s *supervisor) start() error {
	if s.runningLocked() {
		return nil
	}
	file, err := s.check(s.profile)
	if err != nil {
		return err
	}
	return s.startChecked(s.profile, file)
}

func (s *supervisor) stop() error {
	c := s.current
	s.current = nil
	s.coreReady = false
	s.coreGeneration++
	s.failoverRevision++
	s.wakeFailoverMonitor()
	s.cancelBatchLocked()
	err := clearPlatform(s.files.platform, s.files.state)
	if err != nil {
		s.noteOpenWrt("SIA 转发规则清理失败 · " + safeFailureMessage(err))
	} else {
		s.noteOpenWrt("SIA 转发规则已清理")
	}
	if c != nil {
		_ = c.process.Process.Kill()
		select {
		case <-c.done:
		case <-time.After(3 * time.Second):
			if err == nil {
				err = errors.New("等待代理核心退出超时")
			}
		}
		s.diagnostics.noteSwitch("代理已停止")
	}
	return err
}

func (s *supervisor) change(p Profile) error {
	s.failoverRevision++
	if err := p.validate(); err != nil {
		return err
	}
	if err := checkPlatform(s.files.platform, p); err != nil {
		return err
	}
	wasRunning := s.runningLocked()
	configChanged := !sameEngineConfiguration(s.profile, p)
	var path string
	if configChanged {
		var err error
		path, err = s.check(p)
		if err != nil {
			return err
		}
	}
	previous := s.profile
	restore := func() {
		if wasRunning {
			oldConfig, err := s.check(previous)
			if err == nil && s.startChecked(previous, oldConfig) == nil {
				s.note("已恢复上一次可用配置")
				return
			}
			s.note("恢复配置失败，配置文件仍保留，可尝试重新启动")
		}
	}
	if wasRunning && configChanged {
		if err := s.stop(); err != nil {
			restore()
			return err
		}
		if err := s.startChecked(p, path); err != nil {
			restore()
			return err
		}
	}
	if err := saveProfile(s.profilePath(), p); err != nil {
		if wasRunning && configChanged {
			_ = s.stop()
			restore()
		}
		return errors.New("无法保存设置。设置未更新")
	}
	s.profile = p
	s.wakeFailoverMonitor()
	return nil
}

func sameEngineConfiguration(left, right Profile) bool {
	return left.Engine == right.Engine && left.Mode == right.Mode &&
		reflect.DeepEqual(nodesForCoreConfiguration(left.Nodes), nodesForCoreConfiguration(right.Nodes)) &&
		reflect.DeepEqual(left.Selected, right.Selected) &&
		reflect.DeepEqual(left.Custom, right.Custom) && left.LAN == right.LAN &&
		left.Clients == right.Clients && left.LANScope == right.LANScope && left.System == right.System
}

func nodesForCoreConfiguration(nodes []Node) []Node {
	result := append([]Node(nil), nodes...)
	for index := range result {
		result[index].Name = ""
	}
	return result
}

type nodeView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type status struct {
	Version          string                   `json:"version"`
	Platform         string                   `json:"platform"`
	Architecture     string                   `json:"architecture"`
	CoreUpdates      bool                     `json:"core_updates_enabled,omitempty"`
	Engine           string                   `json:"engine"`
	Mode             string                   `json:"mode"`
	Running          bool                     `json:"running"`
	Proxy            string                   `json:"proxy"`
	Groups           []string                 `json:"groups"`
	Nodes            []nodeView               `json:"nodes"`
	Selected         map[string]string        `json:"selected"`
	Rules            []Rule                   `json:"rules"`
	BuiltInRules     []Rule                   `json:"built_in_rules,omitempty"`
	Custom           []Rule                   `json:"custom"`
	Updated          string                   `json:"updated"`
	HasURL           bool                     `json:"has_url"`
	Skipped          int                      `json:"skipped"`
	LAN              bool                     `json:"lan"`
	Clients          string                   `json:"clients"`
	LANScope         string                   `json:"lan_scope"`
	System           bool                     `json:"system"`
	Failover         failoverView             `json:"failover"`
	Periodic         periodicTestView         `json:"periodic_test"`
	Sources          []subscriptionSourceView `json:"subscription_sources"`
	SubscriptionTask *subscriptionTaskView    `json:"subscription_task"`
	Batch            *batchView               `json:"batch"`
	Logs             []string                 `json:"logs"`
	LogLevels        []diagnosticLevel        `json:"log_levels,omitempty"`
}

func (s *supervisor) status() status {
	p := s.profile
	logs, levels := s.diagnostics.snapshotWithLevels()
	v := status{
		Version: version, Platform: s.files.platform, Architecture: runtime.GOARCH, Engine: p.Engine, Mode: p.Mode,
		CoreUpdates: coreUpdatesSupported(s.files.platform),
		Running:     s.runningLocked(), Proxy: listenAddress(proxyPort), Groups: routingGroups, Selected: p.Selected,
		Rules: s.files.localRules, BuiltInRules: s.files.builtInRules, Custom: p.Custom, Updated: p.Updated, HasURL: p.URL != "",
		Skipped: p.Skipped, LAN: p.LAN, Clients: p.Clients, LANScope: p.LANScope, System: p.System,
		Failover: p.failoverStatus(), Periodic: s.periodicStatus(),
		Batch: s.batchViewLocked(), Logs: logs, LogLevels: levels,
		Sources: s.subscriptionSourceViewsLocked(), SubscriptionTask: s.subscriptionTaskViewLocked(),
		Nodes: make([]nodeView, 0, len(p.Nodes)),
	}
	for _, n := range p.Nodes {
		v.Nodes = append(v.Nodes, nodeView{ID: n.ID, Name: n.Name, Kind: n.Kind})
	}
	return v
}

type changes struct {
	Action          string   `json:"action"`
	Engine          string   `json:"engine"`
	Mode            string   `json:"mode"`
	URL             string   `json:"url"`
	Group           string   `json:"group"`
	ID              string   `json:"id"`
	Rule            Rule     `json:"rule"`
	Name            string   `json:"name"`
	Index           int      `json:"index"`
	Enabled         bool     `json:"enabled"`
	Clients         string   `json:"clients"`
	LANScope        string   `json:"lan_scope"`
	Scope           string   `json:"scope"`
	NodeIDs         []string `json:"node_ids"`
	PeriodicEnabled *bool    `json:"periodic_enabled"`
	PeriodicMinutes *int     `json:"periodic_minutes"`
}

func (s *supervisor) mutate(ctx context.Context, c changes) error {
	switch c.Action {
	case "core-check", "core-update":
		return s.startCoreOperationLocked(c.Action, c.Engine)
	case "batch-start":
		if !supportsFullDashboard(s.files.platform) {
			return errors.New("当前设备不支持此设置")
		}
		_, err := s.startBatchLocked()
		return err
	case "batch-cancel":
		if !supportsFullDashboard(s.files.platform) {
			return errors.New("当前设备不支持此设置")
		}
		s.cancelBatchLocked()
		return nil
	case "subscription-cancel":
		if !supportsFullDashboard(s.files.platform) {
			return errors.New("当前设备不支持多订阅")
		}
		return s.cancelSubscriptionTaskLocked()
	case "subscription-add", "subscription-update", "subscription-update-all", "subscription-edit":
		if !supportsFullDashboard(s.files.platform) {
			return errors.New("当前设备不支持多订阅")
		}
		if c.Action == "subscription-edit" && strings.TrimSpace(c.URL) == "" {
			break
		}
		action := c.Action
		if action == "subscription-edit" {
			action = "subscription-replace"
		}
		return s.startSubscriptionTaskLocked(action, c.ID, c.Name, c.URL)
	case "subscription-delete":
		if !supportsFullDashboard(s.files.platform) {
			return errors.New("当前设备不支持多订阅")
		}
		if s.subscriptionTask != nil && !s.subscriptionTask.finished {
			return errors.New("订阅正在更新，请稍候")
		}
	}
	if (c.Action == "subscription" || c.Action == "subscription-edit") &&
		s.subscriptionTask != nil && !s.subscriptionTask.finished {
		return errors.New("订阅正在更新，请稍候")
	}
	previous := s.profile
	p := previous.clone()
	p.prepareSubscriptionSources()
	switch c.Action {
	case "start":
		return s.start()
	case "stop":
		return s.stop()
	case "clear-logs":
		s.diagnostics.clear()
		return nil
	case "engine":
		p.Engine = c.Engine
	case "mode":
		p.Mode = c.Mode
	case "subscription":
		targetURL := strings.TrimSpace(c.URL)
		if targetURL == "" {
			targetURL = p.URL
		}
		if targetURL == "" {
			return errors.New("请先填写订阅链接")
		}
		normalizedURL, err := normalizedSubscriptionURL(targetURL)
		if err != nil {
			return err
		}
		if len(p.Sources) > 0 && duplicateSubscriptionURL(p.Sources, normalizedURL, 0) {
			return errors.New("该订阅链接已存在")
		}
		nodes, skipped, err := s.fetchSubscriptionSource(ctx, normalizedURL)
		if err != nil {
			s.note("订阅更新失败，保留原配置")
			return err
		}
		if len(p.Sources) > 0 {
			p.legacy = false
			p.Sources[0].URL = normalizedURL
			p.Sources[0].Nodes = nodes
			p.Sources[0].Skipped = skipped
			p.Sources[0].Updated = time.Now().Format(time.RFC3339)
			p.Sources[0].LastError = ""
			p.tidySubscriptionSelection()
		} else {
			p.URL = normalizedURL
			p.Nodes, p.Skipped = nodes, skipped
			p.Updated = time.Now().Format(time.RFC3339)
			p.tidySelection()
		}
	case "subscription-edit":
		index, source := p.subscriptionSource(c.ID)
		if source == nil {
			return errors.New("订阅不存在")
		}
		name, err := cleanSubscriptionSourceName(c.Name)
		if err != nil {
			return err
		}
		p.Sources[index].Name = name
		p.legacy = false
		p.syncSubscriptionAggregate()
	case "subscription-delete":
		index, source := p.subscriptionSource(c.ID)
		if source == nil {
			return errors.New("订阅不存在")
		}
		p.Sources = append(p.Sources[:index], p.Sources[index+1:]...)
		p.legacy = false
		p.tidySubscriptionSelection()
		if s.runningLocked() && p.Mode != "direct" && len(p.Nodes) == 0 {
			return errors.New("删除后没有可用节点，请先停止代理或切换到直连模式")
		}
	case "select":
		if !s.nodeAvailable(c.Group, c.ID) {
			return errors.New("节点或分类不存在")
		}
		if c.ID == mainGroup {
			delete(p.Selected, c.Group)
		} else {
			p.Selected[c.Group] = c.ID
		}
	case "rule-add":
		p.Custom = append(p.Custom, c.Rule)
	case "rule-edit":
		if c.Index < 0 || c.Index >= len(p.Custom) {
			return errors.New("自定义规则不存在")
		}
		p.Custom[c.Index] = c.Rule
	case "rule-delete":
		if c.Index < 0 || c.Index >= len(p.Custom) {
			return errors.New("自定义规则不存在")
		}
		p.Custom = append(p.Custom[:c.Index], p.Custom[c.Index+1:]...)
	case "lan":
		if s.files.platform != "openwrt" {
			return errors.New("当前设备不支持此设置")
		}
		scope := c.LANScope
		if scope == "" {
			scope = p.LANScope
		}
		if scope == "" {
			scope = "specific"
		}
		if scope != "specific" && scope != "all" {
			return errors.New("请选择有效的局域网转发范围")
		}
		if scope == "specific" {
			p.Clients = c.Clients
		}
		p.LAN, p.LANScope = c.Enabled, scope
	case "system":
		if s.files.platform != "windows" {
			return errors.New("当前设备不支持此设置")
		}
		p.System = c.Enabled
	case "failover":
		if !supportsFullDashboard(s.files.platform) {
			return errors.New("当前设备不支持自动切换")
		}
		scope := strings.ToLower(strings.TrimSpace(c.Scope))
		if scope != "specific" {
			scope = "all"
		}
		requested := make(map[string]bool, len(c.NodeIDs))
		for _, id := range c.NodeIDs {
			requested[id] = true
		}
		nodeIDs := make([]string, 0, len(c.NodeIDs))
		for _, node := range p.Nodes {
			if requested[node.ID] {
				nodeIDs = append(nodeIDs, node.ID)
			}
		}
		if c.Enabled {
			candidateCount := len(p.Nodes)
			if scope == "specific" {
				candidateCount = len(nodeIDs)
			}
			if candidateCount == 0 {
				return errors.New("请至少选择一个有效候选节点")
			}
		}
		periodicEnabled := p.Periodic.Enabled
		if c.PeriodicEnabled != nil {
			periodicEnabled = *c.PeriodicEnabled
		}
		periodicMinutes := p.Periodic.Minutes
		if c.PeriodicMinutes != nil {
			periodicMinutes = *c.PeriodicMinutes
		}
		if periodicMinutes <= 0 || int64(periodicMinutes) > periodicTestMaximumMinutes {
			return errors.New("定时测速间隔必须是有效的正整数分钟")
		}
		p.Failover = FailoverConfig{Enabled: c.Enabled, Scope: scope, NodeIDs: nodeIDs}
		p.Periodic = PeriodicTestConfig{
			Enabled: c.Enabled && periodicEnabled,
			Minutes: periodicMinutes,
		}
	default:
		return errors.New("无法识别此操作")
	}
	if err := s.change(p); err != nil {
		return err
	}
	switch c.Action {
	case "subscription":
		s.note("订阅已更新 · " + strconv.Itoa(len(p.Nodes)) + " 个节点")
	case "subscription-edit":
		s.note("订阅名称已保存")
	case "subscription-delete":
		s.note("订阅已删除 · " + strconv.Itoa(len(p.Nodes)) + " 个节点")
	case "lan":
		if p.LAN == previous.LAN {
			s.note("局域网转发设置已保存")
		} else if p.LAN {
			s.diagnostics.noteSwitch("已启用局域网转发")
		} else {
			s.diagnostics.noteSwitch("已关闭局域网转发")
		}
	case "system":
		if p.System == previous.System {
			s.note("系统代理设置已保存")
		} else if p.System {
			s.diagnostics.noteSwitch("已启用 Windows 系统代理")
		} else {
			s.diagnostics.noteSwitch("已关闭 Windows 系统代理")
		}
	case "failover":
		if p.Failover.Enabled != previous.Failover.Enabled {
			if p.Failover.Enabled {
				s.diagnostics.noteSwitch("自动切换已开启")
			} else {
				s.diagnostics.noteSwitch("自动切换已关闭")
			}
		}
		if p.Periodic.Enabled != previous.Periodic.Enabled {
			if p.Periodic.Enabled {
				s.diagnostics.noteSwitch("定时测速已开启")
			} else {
				s.diagnostics.noteSwitch("定时测速已关闭")
			}
		}
		if p.Failover.Enabled {
			message := "自动切换设置已保存 · " + p.Failover.Scope
			if p.Periodic.Enabled {
				message += " · 每 " + strconv.Itoa(p.Periodic.Minutes) + " 分钟定时择优"
			}
			s.note(message)
		} else if !previous.Failover.Enabled {
			s.note("自动切换已关闭")
		}
	default:
		s.note("设置已保存")
	}
	return nil
}

func (s *supervisor) nodeAvailable(group, id string) bool {
	for _, g := range routingGroups {
		if group != g {
			continue
		}
		if id == mainGroup {
			return g != mainGroup
		}
		for _, n := range s.profile.Nodes {
			if n.ID == id {
				return true
			}
		}
	}
	return false
}

func (s *supervisor) delay(ctx context.Context, id string) (int, error) {
	s.mu.Lock()
	available := s.runningLocked() && s.nodeAvailable(mainGroup, id)
	generation := s.coreGeneration
	s.mu.Unlock()
	if !available {
		return 0, errors.New("请启动代理并选择有效节点")
	}
	q := url.Values{"timeout": {"6000"}, "url": {"https://www.gstatic.com/generate_204"}}
	var result struct{ Delay int }
	if err := s.coreRequest(ctx, http.MethodGet, "/proxies/"+url.PathEscape(id)+"/delay?"+q.Encode(), nil, &result); err != nil || result.Delay <= 0 {
		return 0, errors.New("该节点测速超时或不可用")
	}
	s.mu.Lock()
	current := s.runningLocked() && s.coreGeneration == generation
	s.mu.Unlock()
	if !current {
		return 0, errors.New("代理核心已切换，请重新测速")
	}
	return result.Delay, nil
}
