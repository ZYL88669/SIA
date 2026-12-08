package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var (
	errNoNodes          = errors.New("订阅未包含可用节点。请确认链接有效，且提供 Clash YAML 或节点链接")
	errEmptyNodes       = errors.New("订阅服务器返回了空节点列表。请检查服务商是否为此链接提供节点")
	errSubscriptionPage = errors.New("订阅地址返回了网页。请检查是否复制了节点订阅链接")
)

const maxSubscription = 4 << 20

func subscription(ctx context.Context, rawURL string) ([]Node, int, error) {
	u, err := parseSubscriptionEndpoint(rawURL)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	client := &http.Client{
		Timeout: 18 * time.Second,
		CheckRedirect: func(req *http.Request, previous []*http.Request) error {
			if len(previous) >= 5 || req.URL.User != nil || (u.Scheme == "https" && req.URL.Scheme != "https") {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	nodes, skipped, err := fetchSubscription(ctx, client, u, "Clash/mihomo SIA/"+version)
	if err != nil && !errors.Is(err, errNoNodes) && !errors.Is(err, errEmptyNodes) && !errors.Is(err, errSubscriptionPage) {
		return nodes, skipped, err
	}
	if hasNonLoopbackEndpoint(nodes) {
		return nodes, skipped, err
	}

	// A Clash response can contain only local placeholders while the generic response contains the remote nodes.
	generic, skippedGeneric, genericErr := fetchSubscription(ctx, client, u, "SIA/"+version)
	if genericErr == nil && (err != nil || hasNonLoopbackEndpoint(generic)) {
		return generic, skippedGeneric, nil
	}
	return nodes, skipped, err
}

func hasNonLoopbackEndpoint(nodes []Node) bool {
	for _, node := range nodes {
		host := strings.TrimSuffix(node.Server, ".")
		if strings.EqualFold(host, "localhost") {
			continue
		}
		address, err := netip.ParseAddr(host)
		if err == nil {
			address = address.Unmap()
			if address.IsLoopback() || address.IsUnspecified() {
				continue
			}
		}
		return true
	}
	return false
}

func fetchSubscription(ctx context.Context, client *http.Client, u *url.URL, agent string) ([]Node, int, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil, 0, errors.New("订阅链接无效")
	}
	req.Header.Set("User-Agent", agent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, errors.New("无法下载订阅。请检查网络和订阅地址")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("订阅服务器返回 HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxSubscription {
		return nil, 0, errors.New("订阅文件超过 4 MB")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubscription+1))
	if err != nil || len(raw) > maxSubscription {
		return nil, 0, errors.New("无法读取订阅或文件超过 4 MB")
	}
	return parseSubscription(raw)
}

type yamlProxy struct {
	Name          string
	Type          string
	Server        string
	Port          int
	Username      string
	Password      string
	UUID          string
	Cipher        string
	AlterID       int `yaml:"alterId"`
	Flow          string
	TLS           bool
	ServerName    string
	SNI           string
	Insecure      bool   `yaml:"skip-cert-verify"`
	Fingerprint   string `yaml:"client-fingerprint"`
	ALPN          []string
	Network       string
	Plugin        string
	PluginOptions yaml.Node `yaml:"plugin-opts"`
	DialerProxy   string    `yaml:"dialer-proxy"`
	Reality       struct {
		PublicKey string `yaml:"public-key"`
		ShortID   string `yaml:"short-id"`
	} `yaml:"reality-opts"`
	WS struct {
		Path      string
		Headers   map[string]string
		EarlyData int `yaml:"max-early-data"`
	} `yaml:"ws-opts"`
	GRPC struct {
		ServiceName string `yaml:"grpc-service-name"`
	} `yaml:"grpc-opts"`
}

func (v yamlProxy) node() (Node, error) {
	if (v.Plugin != "" && v.Plugin != "none") || v.DialerProxy != "" || v.WS.EarlyData > 0 {
		return Node{}, errors.New("节点包含暂不支持的插件或中转设置")
	}
	n := Node{
		Name: v.Name, Kind: v.Type, Server: v.Server, Port: v.Port, User: v.Username, Password: v.Password,
		UUID: v.UUID, Method: v.Cipher, AlterID: v.AlterID, Flow: v.Flow, TLS: v.TLS, Insecure: v.Insecure,
		ServerName: v.ServerName, Fingerprint: v.Fingerprint, ALPN: v.ALPN, Network: v.Network,
		RealityKey: v.Reality.PublicKey, RealityID: v.Reality.ShortID,
	}
	if v.SNI != "" {
		n.ServerName = v.SNI
	}
	if n.Network == "grpc" {
		n.Path = v.GRPC.ServiceName
	}
	if n.Network == "ws" {
		n.Path = v.WS.Path
		for k, val := range v.WS.Headers {
			if !strings.EqualFold(k, "Host") {
				return Node{}, errors.New("节点包含暂不支持的 WebSocket 请求头")
			}
			n.Host = val
		}
	}
	err := n.validate()
	return n, err
}

func parseSubscription(raw []byte) ([]Node, int, error) {
	input := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "\ufeff"))
	// Inspect the payload because some providers label both YAML and Base64 as text/html.
	if !strings.ContainsAny(input, ":<{[") {
		if decoded, err := decode64(input); err == nil && utf8.Valid(decoded) {
			input = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(decoded)), "\ufeff"))
		}
	}
	if strings.HasPrefix(input, "<") {
		return nil, 0, errSubscriptionPage
	}
	content := []byte(input)
	nodes := make([]Node, 0)
	seen := map[string]bool{}
	skipped := 0
	overLimit := false
	add := func(n Node, err error) {
		if err != nil || seen[n.ID] {
			skipped++
			return
		}
		if len(nodes) >= 1500 {
			overLimit = true
			return
		}
		seen[n.ID] = true
		nodes = append(nodes, n)
	}
	var wrapped struct{ Proxies []yaml.Node }
	var entries []yaml.Node
	if err := yaml.Unmarshal(content, &wrapped); err == nil {
		if wrapped.Proxies != nil && len(wrapped.Proxies) == 0 {
			return nil, 0, errEmptyNodes
		}
		entries = wrapped.Proxies
	}
	if len(entries) == 0 {
		_ = yaml.Unmarshal(content, &entries)
	}
	if len(entries) > 0 {
		for _, entry := range entries {
			var p yamlProxy
			if err := entry.Decode(&p); err != nil {
				skipped++
				continue
			}
			add(p.node())
		}
	} else {
		for line := range strings.SplitSeq(input, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") && strings.Contains(line, "://") {
				add(parseLink(line))
			}
		}
	}
	if len(nodes) == 0 {
		return nil, skipped, errNoNodes
	}
	if overLimit {
		return nil, skipped, errors.New("订阅节点超过 1500 个")
	}
	return nodes, skipped, nil
}

func decode64(raw string) ([]byte, error) {
	raw = strings.Join(strings.Fields(raw), "")
	for _, encoding := range []*base64.Encoding{base64.RawURLEncoding, base64.RawStdEncoding} {
		if decoded, err := encoding.DecodeString(strings.TrimRight(raw, "=")); err == nil {
			return decoded, nil
		}
	}
	return nil, errors.New("节点编码无效")
}

func parseLink(line string) (Node, error) {
	if strings.HasPrefix(line, "vmess://") {
		return parseVMess(strings.TrimPrefix(line, "vmess://"))
	}
	if strings.HasPrefix(line, "ss://") {
		return parseShadowsocks(line)
	}
	u, err := url.Parse(line)
	if err != nil {
		return Node{}, errors.New("节点链接无效")
	}
	q := u.Query()
	n := Node{Kind: u.Scheme, Name: u.Fragment, Server: u.Hostname(), Port: parsePort(u.Port())}
	if u.User != nil {
		n.User = u.User.Username()
		n.Password, _ = u.User.Password()
	}
	switch n.Kind {
	case "vless":
		n.UUID, n.User = n.User, ""
	case "trojan", "anytls":
		if n.Password == "" {
			n.Password, n.User = n.User, ""
		}
	case "https":
		n.Kind, n.TLS = "http", true
		if n.Port == 0 {
			n.Port = 443
		}
	case "http":
		if n.Port == 0 {
			n.Port = 80
		}
	}
	n.Flow = q.Get("flow")
	n.Network, n.Path, n.Host = q.Get("type"), q.Get("path"), q.Get("host")
	if n.Network == "grpc" {
		n.Path = q.Get("serviceName")
	}
	n.ServerName, n.Fingerprint = q.Get("sni"), q.Get("fp")
	n.RealityKey, n.RealityID = q.Get("pbk"), q.Get("sid")
	insecure := q.Get("allowInsecure")
	if insecure == "" && strings.EqualFold(n.Kind, "anytls") {
		insecure = q.Get("insecure")
	}
	n.Insecure = insecure == "1" || strings.EqualFold(insecure, "true")
	if v := q.Get("alpn"); v != "" {
		n.ALPN = strings.Split(v, ",")
	}
	security := q.Get("security")
	if security != "" && security != "none" && security != "tls" && security != "reality" {
		return Node{}, errors.New("节点的安全方式暂不支持")
	}
	n.TLS = n.TLS || security == "tls" || security == "reality"
	if security == "reality" && n.RealityKey == "" {
		return Node{}, errors.New("节点缺少 REALITY 公钥")
	}
	if (q.Get("headerType") != "" && q.Get("headerType") != "none") ||
		(q.Get("encryption") != "" && q.Get("encryption") != "none") {
		return Node{}, errors.New("节点包含暂不支持的封装")
	}
	err = n.validate()
	return n, err
}

func parseShadowsocks(line string) (Node, error) {
	body, fragment, _ := strings.Cut(strings.TrimPrefix(line, "ss://"), "#")
	if !strings.Contains(body, "@") {
		decoded, err := decode64(body)
		if err != nil {
			return Node{}, err
		}
		body = string(decoded)
	}
	separator := strings.LastIndex(body, "@")
	if separator < 1 {
		return Node{}, errors.New("Shadowsocks 节点内容无效")
	}
	credentials, err := url.PathUnescape(body[:separator])
	if err != nil {
		return Node{}, err
	}
	if !strings.Contains(credentials, ":") {
		decoded, err := decode64(credentials)
		if err != nil {
			return Node{}, err
		}
		credentials = string(decoded)
	}
	method, password, _ := strings.Cut(credentials, ":")
	u, err := url.Parse("ss://" + body[separator+1:])
	if err != nil || u.Query().Get("plugin") != "" {
		return Node{}, errors.New("Shadowsocks 节点链接或插件暂不支持")
	}
	name, _ := url.PathUnescape(fragment)
	n := Node{Kind: "ss", Name: name, Method: method, Password: password, Server: u.Hostname(), Port: parsePort(u.Port())}
	err = n.validate()
	return n, err
}

func parseVMess(body string) (Node, error) {
	raw, err := decode64(body)
	if err != nil {
		return Node{}, err
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return Node{}, err
	}
	get := func(key string) string {
		switch value := v[key].(type) {
		case string:
			return value
		case float64:
			return strconv.FormatFloat(value, 'f', -1, 64)
		}
		return ""
	}
	if kind := get("type"); kind != "" && kind != "none" && kind != "gun" {
		return Node{}, errors.New("VMess 节点封装暂不支持")
	}
	n := Node{
		Kind: "vmess", Name: get("ps"), Server: get("add"), Port: parsePort(get("port")),
		UUID: get("id"), AlterID: parsePort(get("aid")), Method: get("scy"), TLS: get("tls") == "tls",
		ServerName: get("sni"), Fingerprint: get("fp"), Network: get("net"), Path: get("path"), Host: get("host"),
	}
	if v := get("alpn"); v != "" {
		n.ALPN = strings.Split(v, ",")
	}
	err = n.validate()
	return n, err
}
