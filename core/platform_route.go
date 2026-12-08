package main

import (
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

func checkPlatform(platform string, p Profile) error {
	if !p.LAN || platform != "openwrt" {
		return nil
	}
	if _, err := routerLAN(); err != nil {
		return err
	}
	if p.LANScope != "all" {
		clients, err := parseClients(p.Clients)
		if err != nil {
			return err
		}
		if len(clients) == 0 {
			return errors.New("请填写要使用 SIA 的设备 IPv4 地址")
		}
	}
	raw, err := exec.Command("nft", "-t", "-j", "list", "ruleset").Output()
	if err != nil {
		return errors.New("无法读取路由器防火墙规则")
	}
	return checkNftRules(raw)
}

func checkNftRules(raw []byte) error {
	var ruleset struct {
		Objects []json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &ruleset); err != nil || ruleset.Objects == nil {
		return errors.New("无法解析路由器防火墙规则")
	}
	markers := []string{"passwall", "psw2_", "openclash", "taishan", "tailscale_proxy", "nikki"}
	for _, object := range ruleset.Objects {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(object, &entry); err != nil {
			return errors.New("无法解析路由器防火墙规则")
		}
		rule, ok := entry["rule"]
		if !ok {
			continue
		}
		ruleText := strings.ToLower(string(rule))
		for _, marker := range markers {
			if strings.Contains(ruleText, marker) {
				return errors.New("检测到其他路由代理规则。请停用其透明代理后重试")
			}
		}
	}
	return nil
}

func applyPlatform(platform, state string, p Profile) error {
	switch platform {
	case "windows":
		if p.System {
			return enableSystemProxy(state)
		}
	case "openwrt":
		if p.LAN {
			if err := checkPlatform(platform, p); err != nil {
				return err
			}
			var clients []string
			if p.LANScope != "all" {
				clients, _ = parseClients(p.Clients)
			}
			lan, err := routerLAN()
			if err != nil {
				return err
			}
			return configureRouter(clients, lan, p.LANScope)
		}
	}
	return nil
}

func clearPlatform(platform, state string) error {
	switch platform {
	case "windows":
		return restoreSystemProxy(state)
	case "openwrt":
		return configureRouter(nil, "", "specific")
	}
	return nil
}

var safeIfName = regexp.MustCompile("^[a-zA-Z0-9_.-]{1,15}$")

func routerLAN() (string, error) {
	output, err := exec.Command("ubus", "call", "network.interface.lan", "status").Output()
	var result struct {
		Up     bool
		Device string `json:"l3_device"`
	}
	if err != nil || json.Unmarshal(output, &result) != nil || !result.Up || !safeIfName.MatchString(result.Device) {
		return "", errors.New("未找到可用的 LAN 接口")
	}
	return result.Device, nil
}

func configureRouter(clients []string, lan, scope string) error {
	script := routerScript(clients, lan, scope)
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if err := cmd.Run(); err != nil {
		return errors.New("SIA 防火墙规则更新失败，请检查路由器权限和 nftables")
	}
	return nil
}

func routerScript(clients []string, lan, scope string) string {
	script := "add table inet sia_router\ndelete table inet sia_router\n"
	if len(clients) > 0 || (scope == "all" && lan != "") {
		source := "iifname \"" + lan + "\" "
		macSource := ""
		if scope == "all" {
			macSource = source
		} else {
			source += "ip saddr { " + strings.Join(clients, ", ") + " } "
			macSource = "iifname \"" + lan + "\" ether saddr @managed_dns_macs "
		}
		script += "table inet sia_router {\n"
		if scope != "all" {
			macs := neighborMACs(clients, lan)
			script += " set managed_dns_macs {\n"
			script += "  type ether_addr;\n"
			script += "  flags dynamic,timeout;\n"
			script += "  timeout 1h;\n"
			script += "  size 128;\n"
			if len(macs) > 0 {
				script += "  elements = { " + strings.Join(macs, ", ") + " };\n"
			}
			script += " }\n"
			script += " chain learn_dns_macs { type filter hook prerouting priority mangle - 2; policy accept;\n"
			script += "  " + source + "update @managed_dns_macs { ether saddr timeout 1h }\n"
			script += " }\n"
		}
		script += " chain ingress { type nat hook prerouting priority dstnat - 1; policy accept;\n"
		script += "  " + macSource + "meta nfproto ipv6 meta l4proto { tcp, udp } th dport 53 redirect to :17686\n"
		script += "  " + source + "meta nfproto ipv4 meta l4proto { tcp, udp } th dport 53 redirect to :17686\n"
		script += "  " + source + "fib daddr type != local meta nfproto ipv4 "
		script += "ip daddr != { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/3 } "
		script += "meta l4proto tcp redirect to :17687\n }\n"
		script += " chain guard { type filter hook input priority filter - 1; policy accept;\n"
		script += "  " + source + "meta nfproto ipv4 meta l4proto { tcp, udp } th dport 17686 ct status dnat accept\n"
		script += "  " + macSource + "meta nfproto ipv6 meta l4proto { tcp, udp } th dport 17686 ct status dnat accept\n"
		script += "  " + source + "meta nfproto ipv4 meta l4proto tcp th dport 17687 ct status dnat accept\n"
		script += "  meta l4proto { tcp, udp } th dport { 17686, 17687 } drop\n }\n}\n"
	}
	return script
}

func neighborMACs(clients []string, lan string) []string {
	output, err := exec.Command("ip", "-4", "neigh", "show", "dev", lan).Output()
	if err != nil {
		return nil
	}
	selected := make(map[string]bool, len(clients))
	for _, client := range clients {
		selected[client] = true
	}
	seen := make(map[string]bool)
	var macs []string
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !selected[fields[0]] {
			continue
		}
		incomplete := false
		var parsed net.HardwareAddr
		for index := 1; index < len(fields); index++ {
			switch fields[index] {
			case "INCOMPLETE", "FAILED":
				incomplete = true
			case "lladdr":
				if index+1 < len(fields) {
					parsed, _ = net.ParseMAC(fields[index+1])
				}
			}
		}
		if incomplete || len(parsed) != 6 {
			continue
		}
		value := parsed.String()
		if !seen[value] {
			seen[value] = true
			macs = append(macs, value)
		}
	}
	sort.Strings(macs)
	return macs
}
