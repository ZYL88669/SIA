package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var googleHostOverrideOrder = []string{
	"www.google.com", "google.com", "www.google.com.hk", "google.com.hk",
	"www.gstatic.com", "fonts.gstatic.com", "fonts.googleapis.com",
}

func TestLocalRulesLoadAndKeepRoutingPriority(t *testing.T) {
	state := t.TempDir()
	if rules, err := loadLocalRules(state); err != nil || len(rules) != 0 {
		t.Fatalf("missing local catalog should be optional: %v %v", rules, err)
	}
	local := `{"groups":["old catalog metadata"],"rules":[` +
		`{"type":"domain_suffix","value":"example.test","outbound":"AI 服务"},` +
		`{"type":"domain","value":"direct.example.test","outbound":"DIRECT"}]}`
	if err := os.WriteFile(filepath.Join(state, "rules.local.json"), []byte(local), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := loadLocalRules(state)
	if err != nil || len(rules) != 2 {
		t.Fatalf("local rules did not load: %v %v", rules, err)
	}
	files := engineFiles{state: state, localRules: rules}
	profile := defaultProfile()
	profile.Custom = []Rule{{Type: "domain", Value: "override.example.test", Outbound: "DIRECT"}}
	mihomoRoutes := files.mihomo(profile)["rules"].([]string)
	want := []string{"DOMAIN,override.example.test,DIRECT", "DOMAIN-SUFFIX,example.test,AI 服务", "DOMAIN,direct.example.test,DIRECT"}
	if !slices.Equal(mihomoRoutes[:len(want)], want) {
		t.Fatalf("Mihomo rule order changed: %v", mihomoRoutes)
	}
	singRoutes := files.sing(profile)["route"].(fields)["rules"].([]fields)
	if domain := singRoutes[1]["domain"]; !slices.Equal(domain.([]string), []string{"override.example.test"}) ||
		!slices.Equal(singRoutes[2]["domain_suffix"].([]string), []string{"example.test"}) ||
		singRoutes[2]["outbound"] != "AI 服务" ||
		!slices.Equal(singRoutes[3]["domain"].([]string), []string{"direct.example.test"}) {
		t.Fatalf("sing-box rule order changed: %v", singRoutes[:4])
	}
}

func TestLocalRulesRejectInvalidFiles(t *testing.T) {
	for _, contents := range []string{"{", `{"not_rules":[]}`, `{"rules":[{"type":"domain","value":"example.test","outbound":"invalid"}]}`, strings.Repeat(" ", 1<<20+1)} {
		state := t.TempDir()
		if err := os.WriteFile(filepath.Join(state, "rules.local.json"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadLocalRules(state); err == nil {
			t.Fatal("invalid local rules were accepted")
		}
	}
}

func TestBuiltInRulesSharedAcrossFullDashboards(t *testing.T) {
	windows, err := loadBuiltInRules("windows", nil)
	if err != nil || len(windows) != 456 {
		t.Fatalf("Windows built-in rules = %d, error = %v", len(windows), err)
	}
	router, err := loadBuiltInRules("openwrt", nil)
	if err != nil || !slices.Equal(windows, router) {
		t.Fatalf("OpenWrt rules differ from Windows: %v", err)
	}
	router, err = loadBuiltInRules("openwrt", windows[:312])
	if err != nil || !slices.Equal(windows[312:], router) {
		t.Fatalf("OpenWrt with the original local catalog should add only the 144 supplemental rules: %v", err)
	}

	want := map[string]string{
		"chatgpt.com": "AI 服务", "oaiusercontent.com": "AI 服务", "google.com": "谷歌服务",
		"cursor.com": "AI 服务", "ghcr.io": "常用国外网站", "gitee.com": "DIRECT",
	}
	for _, rule := range windows {
		if rule.Type == "domain_suffix" && rule.Outbound == want[rule.Value] {
			delete(want, rule.Value)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing default suffix rules: %v", want)
	}
}

func TestBuiltInRulesKeepCustomAndLocalOverrides(t *testing.T) {
	local := []Rule{{Type: "domain_suffix", Value: "chatgpt.com", Outbound: "常用国外网站"}}
	builtIn, err := loadBuiltInRules("windows", local)
	if err != nil || len(builtIn) != 455 {
		t.Fatalf("built-in rules with a local override = %d, error = %v", len(builtIn), err)
	}

	files := engineFiles{platform: "windows", builtInRules: builtIn, localRules: local}
	profile := defaultProfile()
	profile.Custom = []Rule{{Type: "domain", Value: "codex-cloud-backend.chatgpt.com", Outbound: "DIRECT"}}
	mihomo := files.mihomo(profile)["rules"].([]string)
	if mihomo[0] != "DOMAIN,codex-cloud-backend.chatgpt.com,DIRECT" ||
		mihomo[1] != "DOMAIN-SUFFIX,chatgpt.com,常用国外网站" ||
		slices.Contains(mihomo, "DOMAIN-SUFFIX,chatgpt.com,AI 服务") ||
		slices.Index(mihomo, "DOMAIN-SUFFIX,openai.com,AI 服务") < 2 {
		t.Fatal("Mihomo did not keep the custom and local rules before the built-in rules")
	}

	sing := singRules(files.sing(profile))
	if !slices.Equal(sing[1]["domain"].([]string), []string{"codex-cloud-backend.chatgpt.com"}) ||
		sing[1]["outbound"] != "DIRECT" ||
		!slices.Equal(sing[2]["domain_suffix"].([]string), []string{"chatgpt.com"}) ||
		sing[2]["outbound"] != "常用国外网站" {
		t.Fatal("sing-box did not keep the custom and local rules before the built-in rules")
	}
	if slices.ContainsFunc(sing[3:], func(route fields) bool {
		suffixes, _ := route["domain_suffix"].([]string)
		return slices.Contains(suffixes, "chatgpt.com")
	}) {
		t.Fatal("sing-box duplicated the local override")
	}
}

func testProfile(mode string, lan bool) Profile {
	return Profile{
		Engine: "sing-box", Mode: mode, LAN: lan,
		Nodes:    []Node{{ID: "n-google", Kind: "http", Server: "127.0.0.1", Port: 8080}},
		Selected: map[string]string{mainGroup: "n-google"},
		Custom:   []Rule{{Type: "domain", Value: "custom.example", Outbound: "谷歌服务"}},
	}
}

func singRules(config fields) []fields {
	return config["route"].(fields)["rules"].([]fields)
}

func singHostOverrides(rules []fields) []fields {
	var result []fields
	for _, rule := range rules {
		if rule["action"] == "route-options" {
			result = append(result, rule)
		}
	}
	return result
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSingOpenWrtGoogleHostOverrides(t *testing.T) {
	for _, mode := range []string{"rule", "global"} {
		t.Run(mode, func(t *testing.T) {
			files := engineFiles{
				platform: "openwrt", geoDir: filepath.Join("..", ".build", "geo"),
				localRules: []Rule{{Type: "domain_suffix", Value: "google.com", Outbound: "谷歌服务"}},
			}
			config := files.sing(testProfile(mode, true))
			rules := singRules(config)
			overrides := singHostOverrides(rules)
			if len(overrides) != len(googleHostOverrideOrder) {
				t.Fatalf("route-options count = %d, want %d", len(overrides), len(googleHostOverrideOrder))
			}
			for index, rule := range overrides {
				host := googleHostOverrideOrder[index]
				if rule["override_address"] != host || !slices.Equal(rule["domain"].([]string), []string{host}) {
					t.Fatalf("override %d does not use exact host %q: %#v", index, host, rule)
				}
				if !slices.Equal(rule["inbound"].([]string), []string{"sia-redirect"}) ||
					!slices.Equal(rule["network"].([]string), []string{"tcp"}) ||
					!slices.Equal(rule["protocol"].([]string), []string{"tls"}) ||
					!slices.Equal(rule["port"].([]int), []int{443}) {
					t.Fatalf("override %q is not restricted to redirect TCP TLS port 443: %#v", host, rule)
				}
				if len(rule) != 7 {
					t.Fatalf("override %q has unexpected fields: %#v", host, rule)
				}
				if _, exists := rule["outbound"]; exists {
					t.Fatalf("override %q must remain non-final: %#v", host, rule)
				}
			}

			if mode == "rule" {
				custom := slices.IndexFunc(rules, func(rule fields) bool {
					return rule["domain"] != nil && slices.Contains(rule["domain"].([]string), "custom.example")
				})
				firstOverride := slices.IndexFunc(rules, func(rule fields) bool {
					return rule["action"] == "route-options"
				})
				if custom < 0 || custom >= firstOverride {
					t.Fatalf("custom rule index %d is not before host overrides", custom)
				}
				local := slices.IndexFunc(rules, func(rule fields) bool {
					return rule["outbound"] == "谷歌服务" &&
						rule["domain_suffix"] != nil &&
						slices.Contains(rule["domain_suffix"].([]string), "google.com")
				})
				lastOverride := slices.IndexFunc(rules, func(rule fields) bool {
					return rule["action"] == "route-options" &&
						rule["domain"].([]string)[0] == googleHostOverrideOrder[len(googleHostOverrideOrder)-1]
				})
				if local <= lastOverride {
					t.Fatalf("local Google group rule index %d is not after host overrides", local)
				}
				cn := slices.IndexFunc(rules, func(rule fields) bool {
					return rule["rule_set"] != nil && rule["outbound"] == "DIRECT"
				})
				if cn < 0 || cn < lastOverride {
					t.Fatalf("built-in fallback index %d is not after host overrides", cn)
				}
			}

			route := config["route"].(fields)
			wantFinal := routeFinal(mode)
			if route["final"] != wantFinal {
				t.Fatalf("route final = %v, want %s", route["final"], wantFinal)
			}
			var selector fields
			for _, outbound := range config["outbounds"].([]fields) {
				if outbound["tag"] == mainGroup {
					selector = outbound
				}
			}
			if selector == nil || selector["default"] != "n-google" {
				t.Fatalf("main group selection changed: %#v", selector)
			}
			if strings.Contains(string(mustJSON(t, config)), "fakeip") ||
				strings.Contains(string(mustJSON(t, config)), "sniff_override_destination") {
				t.Fatal("host routing changed DNS or TLS destination handling")
			}
		})
	}
}

func TestSingGoogleHostOverridesStayScoped(t *testing.T) {
	tests := []struct {
		name, platform, mode string
		lan                  bool
	}{
		{"openwrt direct", "openwrt", "direct", true},
		{"openwrt rule no LAN", "openwrt", "rule", false},
		{"openwrt global no LAN", "openwrt", "global", false},
		{"linux rule", "linux", "rule", true},
		{"android global", "android", "global", true},
		{"windows direct", "windows", "direct", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			files := engineFiles{platform: test.platform, geoDir: filepath.Join("..", ".build", "geo")}
			config := files.sing(testProfile(test.mode, test.lan))
			if overrides := singHostOverrides(singRules(config)); len(overrides) != 0 {
				t.Fatalf("host overrides leaked outside OpenWrt managed rule/global: %#v", overrides)
			}
			if final := config["route"].(fields)["final"]; final != routeFinal(test.mode) {
				t.Fatalf("route final = %v, want %s", final, routeFinal(test.mode))
			}
		})
	}

	profile := testProfile("rule", true)
	profile.Engine = "mihomo"
	config := engineFiles{platform: "openwrt"}.mihomo(profile)
	if strings.Contains(string(mustJSON(t, config)), "route-options") {
		t.Fatal("Mihomo routing changed")
	}
}

func TestSingOpenWrtLocalhostDNSPriority(t *testing.T) {
	for _, mode := range []string{"rule", "global", "direct"} {
		t.Run(mode, func(t *testing.T) {
			files := engineFiles{platform: "openwrt", geoDir: filepath.Join("..", ".build", "geo")}
			config := files.sing(testProfile(mode, true))
			dns := config["dns"].(fields)
			rules := dns["rules"].([]fields)
			if len(rules) < 2 {
				t.Fatalf("DNS rules = %#v, want localhost and private suffixes", rules)
			}
			wantLocalhost := fields{"domain": []string{"localhost"}, "action": "route", "server": "sia-local"}
			if !slices.Equal(rules[0]["domain"].([]string), []string{"localhost"}) ||
				rules[0]["action"] != "route" || rules[0]["server"] != "sia-local" ||
				len(rules[0]) != len(wantLocalhost) {
				t.Fatalf("first DNS rule does not reserve exact localhost locally: %#v", rules[0])
			}
			if !slices.Contains(rules[1]["domain_suffix"].([]string), "home.arpa") ||
				rules[1]["server"] != "sia-local" {
				t.Fatalf("private DNS suffixes changed or moved ahead of localhost: %#v", rules)
			}
			wantFinal := "sia-remote"
			if mode == "direct" {
				wantFinal = "sia-local"
			}
			if dns["final"] != wantFinal {
				t.Fatalf("DNS final = %v, want %s", dns["final"], wantFinal)
			}
			if mode == "rule" {
				cn := slices.IndexFunc(rules, func(rule fields) bool {
					ruleSet, ok := rule["rule_set"].([]string)
					return ok && slices.Equal(ruleSet, []string{"sia-cn-domain"})
				})
				if cn != 2 || rules[cn]["server"] != "sia-local" {
					t.Fatalf("rule-mode CN DNS policy changed or moved before localhost: %#v", rules)
				}
			}

			overrides := singHostOverrides(singRules(config))
			wantOverrides := len(googleHostOverrideOrder)
			if mode == "direct" {
				wantOverrides = 0
			}
			if len(overrides) != wantOverrides {
				t.Fatalf("Google route-options count = %d, want %d", len(overrides), wantOverrides)
			}
		})
	}
}

func TestSingOpenWrtGoogleHostConfigValidation(t *testing.T) {
	profile := testProfile("rule", true)
	node := profile.Nodes[0]
	if err := node.validate(); err != nil {
		t.Fatal(err)
	}
	profile.Nodes[0] = node
	profile.Selected[mainGroup] = node.ID
	if err := profile.validate(); err != nil {
		t.Fatal(err)
	}

	geoDir, err := filepath.Abs(filepath.Join("..", ".build", "geo"))
	if err != nil {
		t.Fatal(err)
	}
	files := engineFiles{platform: "openwrt", geoDir: geoDir}
	config := mustJSON(t, files.sing(profile))
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, config, 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := filepath.Abs(filepath.Join("..", ".build", "cores", "linux-amd64", "sing-box"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath(binary); err != nil {
		t.Skip("local sing-box fixture unavailable")
	}
	output, err := exec.Command(binary, "check", "-c", path).CombinedOutput()
	if err != nil {
		t.Fatalf("sing-box rejected generated config: %v\n%s", err, output)
	}
}
