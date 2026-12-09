package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const version = "0.1.23"

const (
	mainGroup = "节点选择"
	proxyPort = 17689
	corePort  = 17688
	redirPort = 17687
	dnsPort   = 17686
)

type Rule struct {
	Type     string `json:"type"`
	Value    string `json:"value"`
	Label    string `json:"label,omitempty"`
	Outbound string `json:"outbound"`
}

var routingGroups = []string{
	mainGroup, "常用国外网站", "谷歌服务", "游戏平台", "社交媒体",
	"Telegram", "流媒体", "AI 服务", "微软服务",
}

func supportsFullDashboard(platform string) bool {
	return platform == "openwrt" || platform == "windows"
}

func supportsNodeControls(platform string) bool {
	return supportsFullDashboard(platform) || platform == "android"
}

func loadLocalRules(state string) ([]Rule, error) {
	const maxBytes = 1 << 20
	file, err := os.Open(filepath.Join(state, "rules.local.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("无法打开本地分流规则文件")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, errors.New("无法读取本地分流规则文件")
	}
	if len(raw) > maxBytes {
		return nil, errors.New("本地分流规则文件超过 1 MiB")
	}
	rules, err := parseRuleCatalog(raw)
	if err != nil {
		return nil, fmt.Errorf("rules.local.json：%w", err)
	}
	return rules, nil
}

func parseRuleCatalog(raw []byte) ([]Rule, error) {
	const maxRules = 4096
	var catalog struct {
		Rules []Rule `json:"rules"`
	}
	if json.Unmarshal(raw, &catalog) != nil || catalog.Rules == nil {
		return nil, errors.New("分流规则文件格式无效")
	}
	if len(catalog.Rules) > maxRules {
		return nil, fmt.Errorf("分流规则最多支持 %d 条", maxRules)
	}
	for index, rule := range catalog.Rules {
		if err := validateRule(rule); err != nil {
			return nil, fmt.Errorf("分流规则第 %d 条无效：%w", index+1, err)
		}
	}
	return catalog.Rules, nil
}

type Node struct {
	ID          string
	Name        string
	Kind        string
	Server      string
	Port        int
	User        string
	Password    string
	UUID        string
	Method      string
	AlterID     int
	Flow        string
	TLS         bool
	Insecure    bool
	ServerName  string
	Fingerprint string
	ALPN        []string
	RealityKey  string
	RealityID   string
	Network     string
	Path        string
	Host        string
}

func (n *Node) validate() error {
	n.Kind = strings.ToLower(n.Kind)
	n.Server = strings.Trim(strings.TrimSpace(n.Server), "[]")
	if n.Kind == "socks" {
		n.Kind = "socks5"
	}
	if n.Name == "" {
		n.Name = n.Kind + " · " + n.Server
	}
	if len(n.Name) > 240 || strings.ContainsAny(n.Name, "\r\n\x00") ||
		len(n.Server) > 253 || n.Server == "" || strings.ContainsAny(n.Server, " /,\r\n\t\x00") ||
		n.Port < 1 || n.Port > 65535 {
		return errors.New("节点地址、端口或名称无效")
	}
	if n.Network == "tcp" {
		n.Network = ""
	}
	if n.Network != "" && n.Network != "ws" && n.Network != "grpc" {
		return errors.New("节点使用了暂不支持的传输方式")
	}
	switch n.Kind {
	case "ss":
		if n.Method == "" || n.Password == "" {
			return errors.New("Shadowsocks 节点缺少加密方式或密码")
		}
	case "anytls", "trojan":
		n.TLS = true
		if n.Password == "" {
			return errors.New("节点缺少密码")
		}
	case "vless", "vmess":
		parts := strings.Split(n.UUID, "-")
		compact := strings.Join(parts, "")
		_, hexErr := hex.DecodeString(compact)
		if len(parts) != 5 || len(compact) != 32 || hexErr != nil ||
			len(parts[0]) != 8 || len(parts[1]) != 4 || len(parts[2]) != 4 || len(parts[3]) != 4 {
			return errors.New("节点缺少有效 UUID")
		}
	case "socks5", "http":
	default:
		return errors.New("节点协议暂不支持")
	}
	if (n.Kind != "vless" && n.Kind != "vmess" && n.Kind != "trojan") && n.Network != "" {
		return errors.New("节点的传输组合暂不支持")
	}
	if n.Flow != "" && (n.Kind != "vless" || n.Flow != "xtls-rprx-vision") {
		return errors.New("节点的流控方式暂不支持")
	}
	if n.RealityKey != "" {
		n.TLS = true
		if n.Fingerprint == "" {
			n.Fingerprint = "chrome"
		}
		if n.Kind != "vless" {
			return errors.New("节点的 REALITY 组合暂不支持")
		}
	}
	if n.TLS && (n.Kind == "socks5" || n.Kind == "ss") {
		return errors.New("节点使用了暂不支持的 TLS 组合")
	}
	if n.Kind == "vmess" && n.Method == "" {
		n.Method = "auto"
	}
	stable := *n
	stable.ID, stable.Name = "", ""
	raw, _ := json.Marshal(stable)
	hash := sha256.Sum256(raw)
	n.ID = "n-" + hex.EncodeToString(hash[:10])
	return nil
}

type Profile struct {
	Engine   string               `json:"engine"`
	Mode     string               `json:"mode"`
	URL      string               `json:"subscription,omitempty"`
	Nodes    []Node               `json:"nodes,omitempty"`
	Selected map[string]string    `json:"selected"`
	Custom   []Rule               `json:"custom,omitempty"`
	Updated  string               `json:"updated,omitempty"`
	Skipped  int                  `json:"skipped,omitempty"`
	LAN      bool                 `json:"lan,omitempty"`
	Clients  string               `json:"clients,omitempty"`
	LANScope string               `json:"lan_scope,omitempty"`
	System   bool                 `json:"system,omitempty"`
	Failover FailoverConfig       `json:"failover,omitempty"`
	Periodic PeriodicTestConfig   `json:"periodic_test,omitempty"`
	Sources  []SubscriptionSource `json:"subscription_sources,omitempty"`
	legacy   bool
}

func defaultProfile() Profile {
	return Profile{
		Engine: "mihomo", Mode: "rule", Selected: map[string]string{}, LANScope: "specific",
		Failover: FailoverConfig{Scope: "all"},
		Periodic: PeriodicTestConfig{Minutes: periodicTestDefaultMinutes},
	}
}

func loadProfile(path string) (Profile, error) {
	p := defaultProfile()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(raw, &p); err != nil {
		return p, errors.New("本地配置损坏，已停止加载")
	}
	if p.Selected == nil {
		p.Selected = map[string]string{}
	}
	if p.LANScope == "" {
		p.LANScope = "specific"
	}
	if p.Periodic.Minutes == 0 {
		p.Periodic.Minutes = periodicTestDefaultMinutes
	}
	p.prepareSubscriptionSources()
	if err := p.validate(); err != nil {
		return p, err
	}
	return p, nil
}

func (p Profile) clone() Profile {
	p.Nodes = append([]Node(nil), p.Nodes...)
	p.Custom = append([]Rule(nil), p.Custom...)
	p.Sources = append([]SubscriptionSource(nil), p.Sources...)
	for index := range p.Sources {
		p.Sources[index].Nodes = append([]Node(nil), p.Sources[index].Nodes...)
	}
	p.Failover.NodeIDs = append([]string(nil), p.Failover.NodeIDs...)
	m := make(map[string]string, len(p.Selected))
	for k, v := range p.Selected {
		m[k] = v
	}
	p.Selected = m
	return p
}

func (p *Profile) validate() error {
	if p.Engine != "mihomo" && p.Engine != "sing-box" {
		return errors.New("请选择有效的代理核心")
	}
	if p.Mode != "rule" && p.Mode != "global" && p.Mode != "direct" {
		return errors.New("请选择有效的连接模式")
	}
	if p.LANScope == "" {
		p.LANScope = "specific"
	}
	if p.LANScope != "specific" && p.LANScope != "all" {
		return errors.New("请选择有效的局域网转发范围")
	}
	if len(p.Custom) > 500 {
		return errors.New("节点或自定义规则数量超出上限")
	}
	if err := p.validateSubscriptionSources(); err != nil {
		return err
	}
	if len(p.Sources) == 0 && len(p.Nodes) > 1500 {
		return errors.New("节点或自定义规则数量超出上限")
	}
	for _, n := range p.Nodes {
		oldID := n.ID
		if err := n.validate(); err != nil || oldID != n.ID {
			return errors.New("本地节点配置有误，请更新订阅")
		}
	}
	for _, r := range p.Custom {
		if err := validateRule(r); err != nil {
			return err
		}
	}
	if _, err := parseClients(p.Clients); err != nil {
		return err
	}
	if p.Periodic.Minutes == 0 {
		p.Periodic.Minutes = periodicTestDefaultMinutes
	}
	if p.Periodic.Minutes < 0 || int64(p.Periodic.Minutes) > periodicTestMaximumMinutes {
		return errors.New("定时测速间隔必须是有效的正整数分钟")
	}
	p.syncSubscriptionAggregate()
	p.normalizeFailover()
	return nil
}

func validateRule(r Rule) error {
	if len(r.Label) > 80 || len(r.Value) == 0 || len(r.Value) > 244 || strings.ContainsAny(r.Value, ",\r\n\t \x00") {
		return errors.New("规则内容无效")
	}
	if !slices.Contains(routingGroups, r.Outbound) && r.Outbound != "DIRECT" && r.Outbound != "REJECT" {
		return errors.New("请选择规则的出口")
	}
	switch r.Type {
	case "domain", "domain_suffix", "domain_keyword":
		if strings.ContainsAny(r.Value, "/\\*?@") {
			return errors.New("请输入域名或关键词")
		}
	case "ip_cidr":
		if _, err := netip.ParsePrefix(r.Value); err != nil {
			return errors.New("请输入有效的 CIDR 地址段")
		}
	default:
		return errors.New("规则类型暂不支持")
	}
	return nil
}

func parseClients(input string) ([]string, error) {
	parts := strings.FieldsFunc(input, func(r rune) bool {
		return r == ',' || r == '，' || r == '\n' || r == ' ' || r == '\t'
	})
	if len(parts) > 32 {
		return nil, errors.New("最多可配置 32 个设备地址")
	}
	clients := make([]string, 0, len(parts))
	for _, part := range parts {
		a, err := netip.ParseAddr(part)
		if err != nil || !a.Is4() || !a.IsPrivate() {
			return nil, errors.New("透明代理仅接受局域网设备的单个 IPv4 地址")
		}
		if !slices.Contains(clients, a.String()) {
			clients = append(clients, a.String())
		}
	}
	return clients, nil
}

func (p Profile) tidySelection() {
	ids := map[string]bool{}
	for _, n := range p.Nodes {
		ids[n.ID] = true
	}
	for group, selected := range p.Selected {
		if !ids[selected] {
			delete(p.Selected, group)
		}
	}
}

func atomicWrite(path string, content []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sia-stage-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(content)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func saveProfile(path string, p Profile) error {
	p.syncSubscriptionAggregate()
	if p.legacy {
		p.Sources = nil
	}
	payload, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, append(payload, '\n'), 0600)
}

func parsePort(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func listenAddress(port int) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

func decodeRequest(raw []byte, to any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(to); err != nil {
		return errors.New("请求内容无效")
	}
	return nil
}
