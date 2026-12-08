package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLANScopeCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	raw, err := json.Marshal(Profile{
		Engine: "mihomo", Mode: "direct", Selected: map[string]string{},
		LAN: true, Clients: "192.168.1.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	profile, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if profile.LANScope != "specific" {
		t.Fatalf("missing lan_scope loaded as %q", profile.LANScope)
	}
	if defaultProfile().LANScope != "specific" {
		t.Fatal("new profiles must default to specific")
	}
	empty := profile.clone()
	empty.LANScope = ""
	if err := empty.validate(); err != nil || empty.LANScope != "specific" {
		t.Fatalf("empty scope was not normalized: %q %v", empty.LANScope, err)
	}
	all := profile.clone()
	all.LANScope = "all"
	all.Clients = ""
	if err := all.validate(); err != nil {
		t.Fatalf("all scope must not require an IP list: %v", err)
	}
	invalid := profile.clone()
	invalid.LANScope = "selected"
	if err := invalid.validate(); err == nil {
		t.Fatal("invalid lan_scope accepted")
	}
}

func TestRouterScriptScopesAndDisable(t *testing.T) {
	const lan = "br-lan"
	const client = "192.168.1.2"
	specific := routerScript([]string{client}, lan, "specific")
	for _, expected := range []string{
		`iifname "br-lan" ip saddr { 192.168.1.2 }`,
		`iifname "br-lan" ether saddr @managed_dns_macs`,
		`meta nfproto ipv4 meta l4proto { tcp, udp } th dport 53 redirect to :17686`,
		`meta nfproto ipv6 meta l4proto { tcp, udp } th dport 53 redirect to :17686`,
		`fib daddr type != local meta nfproto ipv4`,
		`10.0.0.0/8`,
		`meta l4proto tcp redirect to :17687`,
	} {
		if !strings.Contains(specific, expected) {
			t.Fatalf("specific script missing %q:\n%s", expected, specific)
		}
	}

	all := routerScript(nil, lan, "all")
	for _, expected := range []string{
		`iifname "br-lan" meta nfproto ipv4 meta l4proto { tcp, udp } th dport 53 redirect to :17686`,
		`iifname "br-lan" meta nfproto ipv6 meta l4proto { tcp, udp } th dport 53 redirect to :17686`,
		`iifname "br-lan" fib daddr type != local meta nfproto ipv4`,
		`meta l4proto tcp redirect to :17687`,
	} {
		if !strings.Contains(all, expected) {
			t.Fatalf("all script missing %q:\n%s", expected, all)
		}
	}
	for _, unexpected := range []string{"ip saddr", "managed_dns_macs", "learn_dns_macs"} {
		if strings.Contains(all, unexpected) {
			t.Fatalf("all script unexpectedly contains %q:\n%s", unexpected, all)
		}
	}

	disabled := routerScript(nil, "", "specific")
	if disabled != "add table inet sia_router\ndelete table inet sia_router\n" {
		t.Fatalf("disable script is not a safe table removal:\n%s", disabled)
	}
}
