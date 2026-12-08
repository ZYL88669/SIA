package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type fields = map[string]any

const rejectOutbound = "REJECT"
const dohEndpoint = "https://1.1.1.1/dns-query"
const dohServerName = "cloudflare-dns.com"

type engineFiles struct {
	platform, state, assets, geoDir, secret string
	localRules                              []Rule
	builtInRules                            []Rule
	coreInstalls                            map[string]coreInstall
}

func (f engineFiles) executableName(engine string) string {
	name := engine
	if f.platform == "android" {
		name = "libsia" + strings.ReplaceAll(engine, "-", "") + ".so"
	} else if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func (f engineFiles) executable(engine string) string {
	name := f.executableName(engine)
	if active := f.coreInstalls[engine]; active.valid() {
		return filepath.Join(coreInstallRoot(f.state, engine), active.Folder, name)
	}
	return filepath.Join(f.assets, name)
}

func (f engineFiles) geo(name, extension string) string {
	return filepath.Join(f.geoDir, name+extension)
}

func (f engineFiles) encode(p Profile) ([]byte, error) {
	if p.Engine == "mihomo" {
		return yaml.Marshal(f.mihomo(p))
	}
	return json.MarshalIndent(f.sing(p), "", "  ")
}

func (f engineFiles) args(engine, config string, check bool) []string {
	if engine == "mihomo" {
		args := []string{"-d", f.state, "-f", config}
		if check {
			args = append(args, "-t")
		}
		return args
	}
	command := "run"
	if check {
		command = "check"
	}
	return []string{command, "-D", f.state, "-c", config}
}

func routeFinal(mode string) string {
	if mode == "direct" {
		return "DIRECT"
	}
	return mainGroup
}

func lanDNSEnabled(platform string, p Profile) bool {
	return platform == "openwrt" && p.LAN
}

func mihomoDNS(p Profile) fields {
	dns := fields{
		"enable": true, "listen": "[::]:" + strconv.Itoa(dnsPort),
		"enhanced-mode": "redir-host", "use-hosts": true, "use-system-hosts": true,
		"default-nameserver": []string{"system://"}, "proxy-server-nameserver": []string{"system://"},
		"direct-nameserver": []string{"system://"}, "direct-nameserver-follow-policy": true,
	}
	if p.Mode == "direct" {
		dns["nameserver"] = []string{"system://"}
		return dns
	}
	dns["nameserver"] = []string{dohEndpoint + "#" + mainGroup}
	policy := fields{
		"+.lan": "system://", "+.local": "system://", "+.home.arpa": "system://",
		"+.in-addr.arpa": "system://", "+.ip6.arpa": "system://",
	}
	if p.Mode == "rule" {
		policy["rule-set:sia-cn-domain"] = "system://"
	}
	dns["nameserver-policy"] = policy
	return dns
}

func singDNS(p Profile) fields {
	servers := []fields{{"type": "local", "tag": "sia-local"}}
	final := "sia-local"
	if p.Mode != "direct" {
		servers = append(servers, fields{
			"type": "https", "tag": "sia-remote", "server": "1.1.1.1", "server_port": 443,
			"path": "/dns-query", "detour": mainGroup,
			"tls": fields{"enabled": true, "server_name": dohServerName},
		})
		final = "sia-remote"
	}
	rules := []fields{
		{
			"domain": []string{"localhost"},
			"action": "route", "server": "sia-local",
		},
		{
			"domain_suffix": []string{"lan", "local", "home.arpa", "in-addr.arpa", "ip6.arpa"},
			"action":        "route", "server": "sia-local",
		},
	}
	if p.Mode == "rule" {
		rules = append(rules, fields{"rule_set": []string{"sia-cn-domain"}, "action": "route", "server": "sia-local"})
	}
	return fields{"servers": servers, "rules": rules, "final": final}
}

var privateNetworks = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
}

func (f engineFiles) fallbackRules() []Rule {
	rules := slices.Concat(f.localRules, f.builtInRules)
	for _, value := range privateNetworks {
		rules = append(rules, Rule{Type: "ip_cidr", Value: value, Outbound: "DIRECT"})
	}
	return rules
}

func (f engineFiles) orderedRules(p Profile) []Rule {
	if p.Mode != "rule" {
		return nil
	}
	return append(slices.Clone(p.Custom), f.fallbackRules()...)
}

func groupMembers(p Profile, group string) []string {
	members := make([]string, 0, len(p.Nodes)+1)
	if group != mainGroup {
		members = append(members, mainGroup)
	}
	for _, n := range p.Nodes {
		members = append(members, n.ID)
	}
	if len(members) == 0 {
		members = append(members, rejectOutbound)
	}
	if index := slices.Index(members, p.Selected[group]); index > 0 {
		members[0], members[index] = members[index], members[0]
	}
	return members
}

func mihomoNode(n Node) fields {
	proxy := fields{"name": n.ID, "type": n.Kind, "server": n.Server, "port": n.Port}
	switch n.Kind {
	case "ss":
		proxy["cipher"], proxy["password"], proxy["udp"] = n.Method, n.Password, true
	case "vless":
		proxy["uuid"], proxy["udp"] = n.UUID, true
		if n.Flow != "" {
			proxy["flow"] = n.Flow
		}
	case "vmess":
		proxy["uuid"], proxy["alterId"], proxy["cipher"], proxy["udp"] = n.UUID, n.AlterID, n.Method, true
	case "trojan", "anytls":
		proxy["password"], proxy["udp"] = n.Password, true
	case "socks5", "http":
		if n.User != "" {
			proxy["username"], proxy["password"] = n.User, n.Password
		}
		if n.Kind == "socks5" {
			proxy["udp"] = true
		}
	}
	if n.TLS {
		proxy["tls"], proxy["skip-cert-verify"] = true, n.Insecure
		if n.ServerName != "" {
			if n.Kind == "trojan" || n.Kind == "anytls" || n.Kind == "http" || n.Kind == "socks5" {
				proxy["sni"] = n.ServerName
			} else {
				proxy["servername"] = n.ServerName
			}
		}
		if n.Fingerprint != "" {
			proxy["client-fingerprint"] = n.Fingerprint
		}
		if len(n.ALPN) > 0 {
			proxy["alpn"] = n.ALPN
		}
	}
	if n.RealityKey != "" {
		proxy["reality-opts"] = fields{"public-key": n.RealityKey, "short-id": n.RealityID}
	}
	switch n.Network {
	case "ws":
		options := fields{"path": n.Path}
		if n.Host != "" {
			options["headers"] = fields{"Host": n.Host}
		}
		proxy["network"], proxy["ws-opts"] = "ws", options
	case "grpc":
		proxy["network"], proxy["grpc-opts"] = "grpc", fields{"grpc-service-name": n.Path}
	}
	return proxy
}

func (f engineFiles) mihomo(p Profile) fields {
	var proxies, groups []fields
	for _, n := range p.Nodes {
		proxies = append(proxies, mihomoNode(n))
	}
	for _, name := range routingGroups {
		groups = append(groups, fields{"type": "select", "name": name, "proxies": groupMembers(p, name)})
	}
	config := fields{
		"mode": "rule", "mixed-port": proxyPort, "bind-address": "127.0.0.1", "allow-lan": false,
		"log-level": "info", "ipv6": true, "external-controller": listenAddress(corePort), "secret": f.secret,
		"profile": fields{"store-selected": false, "store-fake-ip": false},
		"proxies": proxies, "proxy-groups": groups,
	}
	if f.platform == "openwrt" && p.LAN {
		config["listeners"] = []fields{{"name": "sia-redirect", "type": "redir", "listen": "0.0.0.0", "port": redirPort}}
		config["sniffer"] = fields{
			"enable": true, "parse-pure-ip": true, "override-destination": false,
			"sniff": fields{"HTTP": fields{"ports": []int{80, 8080}}, "TLS": fields{"ports": []int{443, 8443}}},
		}
		config["dns"] = mihomoDNS(p)
	}
	var rules []string
	for _, r := range f.orderedRules(p) {
		name := strings.ReplaceAll(strings.ToUpper(r.Type), "_", "-")
		suffix := ""
		if r.Type == "ip_cidr" {
			if strings.Contains(r.Value, ":") {
				name = "IP-CIDR6"
			}
			suffix = ",no-resolve"
		}
		rules = append(rules, name+","+r.Value+","+r.Outbound+suffix)
	}
	if p.Mode == "rule" {
		config["rule-providers"] = fields{
			"sia-cn-domain": fields{"type": "file", "behavior": "domain", "format": "mrs", "path": f.geo("cn-domains", ".mrs")},
			"sia-cn-ip":     fields{"type": "file", "behavior": "ipcidr", "format": "mrs", "path": f.geo("cn-ips", ".mrs")},
		}
		rules = append(rules, "RULE-SET,sia-cn-domain,DIRECT", "RULE-SET,sia-cn-ip,DIRECT,no-resolve")
	}
	config["rules"] = append(rules, "MATCH,"+routeFinal(p.Mode))
	return config
}

func singNode(n Node) fields {
	out := fields{"tag": n.ID, "type": n.Kind, "server": n.Server, "server_port": n.Port}
	switch n.Kind {
	case "ss":
		out["type"], out["method"], out["password"] = "shadowsocks", n.Method, n.Password
	case "vless":
		out["uuid"] = n.UUID
		if n.Flow != "" {
			out["flow"] = n.Flow
		}
	case "vmess":
		out["uuid"], out["alter_id"], out["security"] = n.UUID, n.AlterID, n.Method
	case "trojan", "anytls":
		out["password"] = n.Password
	case "socks5", "http":
		if n.Kind == "socks5" {
			out["type"], out["version"] = "socks", "5"
		}
		if n.User != "" {
			out["username"], out["password"] = n.User, n.Password
		}
	}
	if n.TLS && n.Kind != "socks5" {
		tls := fields{"enabled": true, "insecure": n.Insecure}
		if n.ServerName != "" {
			tls["server_name"] = n.ServerName
		}
		if n.Fingerprint != "" {
			tls["utls"] = fields{"enabled": true, "fingerprint": n.Fingerprint}
		}
		if len(n.ALPN) > 0 {
			tls["alpn"] = n.ALPN
		}
		if n.RealityKey != "" {
			tls["reality"] = fields{"enabled": true, "public_key": n.RealityKey, "short_id": n.RealityID}
		}
		out["tls"] = tls
	}
	switch n.Network {
	case "ws":
		transport := fields{"type": "ws", "path": n.Path}
		if n.Host != "" {
			transport["headers"] = fields{"Host": n.Host}
		}
		out["transport"] = transport
	case "grpc":
		out["transport"] = fields{"type": "grpc", "service_name": n.Path}
	}
	return out
}

func (f engineFiles) sing(p Profile) fields {
	inbounds := []fields{{"type": "mixed", "tag": "sia-mixed", "listen": "127.0.0.1", "listen_port": proxyPort}}
	if f.platform == "openwrt" && p.LAN {
		inbounds = append(inbounds,
			fields{"type": "redirect", "tag": "sia-redirect", "listen": "0.0.0.0", "listen_port": redirPort},
			fields{
				"type": "direct", "tag": "sia-dns", "listen": "::", "listen_port": dnsPort,
				"network": []string{"tcp", "udp"},
			},
		)
	}
	outbounds := []fields{
		{"type": "direct", "tag": "DIRECT"},
		{"type": "selector", "tag": rejectOutbound, "outbounds": []string{"sia-unavailable"}},
		{"type": "socks", "tag": "sia-unavailable", "server": "127.0.0.1", "server_port": 1, "version": "5"},
	}
	for _, n := range p.Nodes {
		outbounds = append(outbounds, singNode(n))
	}
	for _, group := range routingGroups {
		members := groupMembers(p, group)
		outbounds = append(outbounds, fields{"type": "selector", "tag": group, "outbounds": members, "default": members[0]})
	}
	rules := []fields{{"action": "sniff"}}
	if lanDNSEnabled(f.platform, p) {
		rules = append(rules, fields{"inbound": []string{"sia-dns"}, "action": "hijack-dns"})
	}
	if f.platform == "android" {
		rules = append(rules, fields{"protocol": "dns", "action": "hijack-dns"})
	}
	if p.Mode == "rule" {
		rules = appendSingRoutes(rules, p.Custom)
	}
	if f.platform == "openwrt" && p.LAN && p.Mode != "direct" {
		rules = appendSingGoogleHostRoutes(rules)
	}
	if p.Mode == "rule" {
		rules = appendSingRoutes(rules, f.fallbackRules())
	}
	route := fields{"final": routeFinal(p.Mode), "default_domain_resolver": "sia-local"}
	if p.Mode == "rule" {
		route["rule_set"] = []fields{
			{"type": "local", "tag": "sia-cn-domain", "format": "binary", "path": f.geo("cn-domains", ".srs")},
			{"type": "local", "tag": "sia-cn-ip", "format": "binary", "path": f.geo("cn-ips", ".srs")},
		}
		rules = append(rules, fields{"rule_set": []string{"sia-cn-domain", "sia-cn-ip"}, "action": "route", "outbound": "DIRECT"})
	}
	route["rules"] = rules
	dns := fields{"servers": []fields{{"type": "local", "tag": "sia-local"}}, "final": "sia-local"}
	if lanDNSEnabled(f.platform, p) {
		dns = singDNS(p)
	}
	return fields{
		"log":      fields{"level": "info"},
		"dns":      dns,
		"inbounds": inbounds, "outbounds": outbounds, "route": route,
		"experimental": fields{"clash_api": fields{"external_controller": listenAddress(corePort), "secret": f.secret}},
	}
}

func appendSingRoutes(rules []fields, source []Rule) []fields {
	for _, r := range source {
		rule := fields{r.Type: []string{r.Value}, "action": "route", "outbound": r.Outbound}
		if r.Outbound == rejectOutbound {
			delete(rule, "outbound")
			rule["action"] = "reject"
		}
		rules = append(rules, rule)
	}
	return rules
}

func appendSingGoogleHostRoutes(rules []fields) []fields {
	hosts := [...]string{
		"www.google.com", "google.com", "www.google.com.hk", "google.com.hk",
		"www.gstatic.com", "fonts.gstatic.com", "fonts.googleapis.com",
	}
	for _, host := range hosts {
		rules = append(rules, fields{
			"inbound": []string{"sia-redirect"}, "network": []string{"tcp"},
			"protocol": []string{"tls"}, "port": []int{443},
			"domain": []string{host}, "action": "route-options", "override_address": host,
		})
	}
	return rules
}

func mediaBinaryPath(platform, data string) (string, error) {
	if data != "" {
		return filepath.Abs(data)
	}
	if platform == "openwrt" || platform == "linux" {
		if _, err := os.Stat("/usr/lib/sia"); err == nil {
			return "/usr/lib/sia", nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(exe)
	if runtime.GOOS == "windows" {
		dir = filepath.Join(dir, "assets")
	}
	return dir, nil
}

func platformName() string {
	switch runtime.GOOS {
	case "android", "windows", "linux":
		return runtime.GOOS
	}
	return fmt.Sprint(runtime.GOOS)
}
