package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testHTTPNode(t *testing.T, name string, port int) Node {
	t.Helper()
	node := Node{Kind: "http", Name: name, Server: "127.0.0.1", Port: port}
	if err := node.validate(); err != nil {
		t.Fatal(err)
	}
	return node
}

func testSubscriptionSupervisor(t *testing.T, profile Profile) *supervisor {
	t.Helper()
	state := t.TempDir()
	return &supervisor{
		files:   engineFiles{platform: "openwrt", state: state},
		profile: profile,
		client:  &http.Client{Timeout: 2 * time.Second},
		configCheck: func(p Profile) (string, error) {
			return filepath.Join(state, "engine-"+p.Engine+".conf"), nil
		},
	}
}

func startSubscriptionAction(t *testing.T, s *supervisor, action, id, name, rawURL string) error {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startSubscriptionTaskLocked(action, id, name, rawURL)
}

func waitSubscriptionTask(t *testing.T, s *supervisor) subscriptionTaskView {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		var view *subscriptionTaskView
		if s.subscriptionTask != nil {
			copy := s.subscriptionTask.view
			copy.Targets = append([]string(nil), copy.Targets...)
			view = &copy
		}
		s.mu.Unlock()
		if view != nil && !view.Running {
			return *view
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("subscription task did not finish")
	return subscriptionTaskView{}
}

type mutableSubscriptionServer struct {
	mu      sync.Mutex
	fail    bool
	proxies []map[string]any
	server  *httptest.Server
}

func newMutableSubscriptionServer(t *testing.T, nodes ...Node) *mutableSubscriptionServer {
	t.Helper()
	source := &mutableSubscriptionServer{}
	source.setNodes(nodes...)
	source.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		source.mu.Lock()
		defer source.mu.Unlock()
		if source.fail {
			http.Error(w, "token=must-not-leak", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"proxies": source.proxies})
	}))
	t.Cleanup(source.server.Close)
	return source
}

func (s *mutableSubscriptionServer) setNodes(nodes ...Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proxies = nil
	for _, node := range nodes {
		s.proxies = append(s.proxies, map[string]any{
			"name": node.Name, "type": node.Kind, "server": node.Server, "port": node.Port,
		})
	}
}

func (s *mutableSubscriptionServer) setFailure(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = fail
}

func profileWithSources(t *testing.T, sources ...SubscriptionSource) Profile {
	t.Helper()
	p := defaultProfile()
	p.Sources = sources
	p.tidySubscriptionSelection()
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	return p
}

func testHTTPNodes(t *testing.T, prefix string, firstPort, count int) []Node {
	t.Helper()
	nodes := make([]Node, 0, count)
	for index := range count {
		nodes = append(nodes, testHTTPNode(t, fmt.Sprintf("%s-%d", prefix, index), firstPort+index))
	}
	return nodes
}

func TestLegacySubscriptionProfileLoadsWithoutRewrite(t *testing.T) {
	node := testHTTPNode(t, "旧节点", 18081)
	legacy := Profile{
		Engine: "sing-box", Mode: "global", URL: "https://example.invalid/sub?token=legacy-secret",
		Nodes: []Node{node}, Selected: map[string]string{mainGroup: node.ID, "AI 服务": node.ID},
		Custom:  []Rule{{Type: "domain", Value: "custom.example", Outbound: "DIRECT"}},
		Updated: "2026-12-01T10:00:00+08:00", Skipped: 2, LAN: true, Clients: "192.168.50.20",
		LANScope: "all",
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	before := sha256.Sum256(raw)

	profile, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	after := sha256.Sum256(afterRaw)
	if before != after {
		t.Fatal("loading a legacy profile rewrote the file")
	}
	if len(profile.Sources) != 1 || profile.Sources[0].ID != legacySubscriptionID ||
		profile.Sources[0].Name != legacySubscriptionName {
		t.Fatalf("legacy source view = %+v", profile.Sources)
	}
	if !sameEngineConfiguration(profile, legacy) || profile.Selected[mainGroup] != node.ID ||
		profile.Selected["AI 服务"] != node.ID || profile.URL != legacy.URL ||
		profile.Updated != legacy.Updated || profile.Skipped != legacy.Skipped {
		t.Fatalf("legacy profile fields changed: %+v", profile)
	}
	s := &supervisor{files: engineFiles{platform: "openwrt"}, profile: profile}
	statusJSON, err := json.Marshal(s.status())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(statusJSON, []byte("legacy-secret")) || bytes.Contains(statusJSON, []byte("example.invalid")) {
		t.Fatalf("status exposed subscription URL: %s", statusJSON)
	}
	if !bytes.Contains(statusJSON, []byte(legacySubscriptionName)) {
		t.Fatalf("status omitted legacy source name: %s", statusJSON)
	}

	settingsOnly := profile.clone()
	settingsOnly.Mode = "direct"
	settingsOnly.LAN = false
	if err := saveProfile(path, settingsOnly); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var storedFields map[string]json.RawMessage
	if err := json.Unmarshal(stored, &storedFields); err != nil {
		t.Fatal(err)
	}
	if _, found := storedFields["subscription_sources"]; found {
		t.Fatal("settings-only save rewrote a legacy profile into the multi-source format")
	}
	if !bytes.Contains(stored, []byte("legacy-secret")) || !bytes.Contains(stored, []byte(node.ID)) {
		t.Fatal("settings-only save lost the legacy subscription or nodes")
	}
	reloaded, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Mode != "direct" || reloaded.LAN || len(reloaded.Sources) != 1 ||
		reloaded.Sources[0].ID != legacySubscriptionID || reloaded.URL != legacy.URL {
		t.Fatalf("legacy settings or source view did not survive reload: %+v", reloaded)
	}
}

func TestLegacyMalformedSubscriptionURLStillLoads(t *testing.T) {
	node := testHTTPNode(t, "旧节点", 18081)
	legacy := Profile{
		Engine: "mihomo", Mode: "direct", URL: "not-a-valid-url",
		Nodes: []Node{node}, Selected: map[string]string{mainGroup: node.ID},
		LANScope: "specific",
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	profile, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !profile.legacy || profile.URL != legacy.URL || len(profile.Nodes) != 1 ||
		profile.Selected[mainGroup] != node.ID {
		t.Fatalf("malformed legacy subscription did not load safely: %+v", profile)
	}
}

func TestSubscriptionURLNormalizationDuplicateAndValidation(t *testing.T) {
	first, err := normalizedSubscriptionURL("HTTPS://Example.COM:443/subscription?token=a%2Fb&x=1#fragment")
	if err != nil {
		t.Fatal(err)
	}
	second, err := normalizedSubscriptionURL("https://example.com/subscription?token=a%2Fb&x=1")
	if err != nil {
		t.Fatal(err)
	}
	if first != second || !strings.Contains(first, "token=a%2Fb&x=1") {
		t.Fatalf("normalization changed query content or duplicate identity: %q %q", first, second)
	}
	queryCase, err := normalizedSubscriptionURL("https://example.com/subscription?token=a%2fb&x=1")
	if err != nil {
		t.Fatal(err)
	}
	if queryCase == first {
		t.Fatal("query content must remain case-sensitive")
	}
	for _, invalid := range []string{
		"", "ftp://example.com/sub", "https://user:pass@example.com/sub",
		"https:///missing-host", "not a url",
	} {
		if _, err := normalizedSubscriptionURL(invalid); err == nil {
			t.Fatalf("invalid URL accepted: %q", invalid)
		}
	}

	a := SubscriptionSource{ID: "sub-a", Name: "线路 A", URL: first}
	s := testSubscriptionSupervisor(t, profileWithSources(t, a))
	if err := startSubscriptionAction(t, s, "subscription-add", "", "重复", second); err == nil ||
		!strings.Contains(err.Error(), "已存在") {
		t.Fatalf("duplicate URL result = %v", err)
	}
	if duplicateSubscriptionURL([]SubscriptionSource{a, {ID: "sub-c", URL: "https://example.com/other"}}, first, -1) != true {
		t.Fatal("normalized duplicate was not detected")
	}
	if err := startSubscriptionAction(t, s, "subscription-add", "", "坏链接", "not-a-link"); err == nil {
		t.Fatal("invalid add URL was accepted")
	}
	if err := startSubscriptionAction(t, s, "subscription-add", "", "https://secret.invalid/name", "https://example.com/third"); err == nil {
		t.Fatal("URL-like source name was accepted")
	}
	third := newMutableSubscriptionServer(t, testHTTPNode(t, "第三条", 18091))
	if err := startSubscriptionAction(t, s, "subscription-add", "", "短名称", third.server.URL+"/sub"); err != nil {
		t.Fatal(err)
	}
	waitSubscriptionTask(t, s)
}

func TestStableNodeMergeSameNameAndDeleteUniqueNodes(t *testing.T) {
	first := testHTTPNode(t, "东京", 18081)
	secondIdentity := testHTTPNode(t, "东京", 18082)
	onlyB := testHTTPNode(t, "大阪", 18083)
	sameConfigDifferentName := first
	sameConfigDifferentName.Name = "东京备用名称"
	if err := sameConfigDifferentName.validate(); err != nil {
		t.Fatal(err)
	}
	if sameConfigDifferentName.ID != first.ID {
		t.Fatal("node ID depends on display name")
	}
	sourceA := SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: "https://example.com/a", Nodes: []Node{first, secondIdentity},
		Updated: "2026-12-01T10:00:00+08:00",
	}
	sourceB := SubscriptionSource{
		ID: "sub-b", Name: "线路 B", URL: "https://example.com/b", Nodes: []Node{sameConfigDifferentName, onlyB},
		Updated: "2026-12-01T11:00:00+08:00",
	}
	p := profileWithSources(t, sourceA, sourceB)
	p.Selected = map[string]string{mainGroup: first.ID, "AI 服务": onlyB.ID}
	p.tidySubscriptionSelection()
	if len(p.Nodes) != 3 {
		t.Fatalf("merged nodes = %d, want 3: %+v", len(p.Nodes), p.Nodes)
	}
	if p.Nodes[0].Name != "东京" {
		t.Fatalf("first source name did not win: %+v", p.Nodes)
	}
	if first.ID == secondIdentity.ID {
		t.Fatal("same display name with different connection identity was merged")
	}
	if p.Selected["AI 服务"] != onlyB.ID || p.Selected[mainGroup] != first.ID {
		t.Fatalf("selection was not retained: %+v", p.Selected)
	}
	p.Sources = append(p.Sources[:1], p.Sources[2:]...)
	p.tidySubscriptionSelection()
	if len(p.Nodes) != 2 {
		t.Fatalf("deleting source B left %d nodes: %+v", len(p.Nodes), p.Nodes)
	}
	for _, node := range p.Nodes {
		if node.ID == onlyB.ID {
			t.Fatal("source B unique node survived deletion")
		}
	}
	if _, found := p.Selected["AI 服务"]; found {
		t.Fatal("selection for removed source B unique node was retained")
	}
}

func TestSubscriptionReplaceUsesOriginalURLAndRefreshesSavedURL(t *testing.T) {
	shared := testHTTPNode(t, "共享", 18081)
	onlyB := testHTTPNode(t, "仅 B", 18082)
	replacementNode := testHTTPNode(t, "替换节点", 18091)
	refreshedNode := testHTTPNode(t, "刷新节点", 18092)
	replacement := newMutableSubscriptionServer(t, shared, replacementNode)
	failing := newMutableSubscriptionServer(t, testHTTPNode(t, "失败节点", 18093))
	failing.setFailure(true)
	profile := profileWithSources(t,
		SubscriptionSource{
			ID: "sub-a", Name: "线路 A", URL: "https://example.invalid/a",
			Nodes: []Node{shared}, Updated: "2026-12-01T10:00:00+08:00",
		},
		SubscriptionSource{
			ID: "sub-b", Name: "线路 B", URL: "https://example.invalid/b",
			Nodes: []Node{onlyB}, Updated: "2026-12-02T10:00:00+08:00",
		},
	)
	profile.Selected = map[string]string{mainGroup: shared.ID, "AI 服务": onlyB.ID}
	profile.tidySubscriptionSelection()
	s := testSubscriptionSupervisor(t, profile)
	replacementURL := replacement.server.URL + "/new?token=replacement-secret"

	if err := startSubscriptionAction(t, s, "subscription-replace", "sub-a", "线路 A 新", replacementURL); err != nil {
		t.Fatal(err)
	}
	view := waitSubscriptionTask(t, s)
	if view.Action != "replace" || view.Succeeded != 1 || view.Failed != 0 || view.Error != "" {
		t.Fatalf("replace result = %+v", view)
	}
	s.mu.Lock()
	afterReplace := s.profile.clone()
	s.mu.Unlock()
	if afterReplace.Sources[0].URL != replacementURL ||
		len(afterReplace.Sources[0].Nodes) != 2 ||
		afterReplace.Sources[0].Nodes[1].ID != replacementNode.ID ||
		afterReplace.Sources[0].Name != "线路 A 新" ||
		afterReplace.Sources[1].URL != "https://example.invalid/b" ||
		len(afterReplace.Sources[1].Nodes) != 1 ||
		afterReplace.Sources[1].Nodes[0].ID != onlyB.ID {
		t.Fatalf("successful replacement result = %+v", afterReplace.Sources)
	}
	if afterReplace.Selected[mainGroup] != shared.ID || afterReplace.Selected["AI 服务"] != onlyB.ID {
		t.Fatalf("group selections were not preserved: %+v", afterReplace.Selected)
	}

	if err := startSubscriptionAction(
		t, s, "subscription-replace", "sub-b", "重复线路", replacementURL,
	); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("duplicate replacement result = %v", err)
	}

	replacement.setNodes(shared, refreshedNode)
	if err := startSubscriptionAction(t, s, "subscription-update", "sub-a", "", ""); err != nil {
		t.Fatal(err)
	}
	view = waitSubscriptionTask(t, s)
	if view.Succeeded != 1 || view.Failed != 0 {
		t.Fatalf("refresh result = %+v", view)
	}
	s.mu.Lock()
	afterRefresh := s.profile.clone()
	s.mu.Unlock()
	if afterRefresh.Sources[0].URL != replacementURL ||
		afterRefresh.Sources[0].Nodes[1].ID != refreshedNode.ID ||
		afterRefresh.Sources[1].Nodes[0].ID != onlyB.ID {
		t.Fatalf("refresh did not use the saved replacement URL: %+v", afterRefresh.Sources)
	}

	failedURL := failing.server.URL + "/failed?token=failure-secret"
	if err := startSubscriptionAction(t, s, "subscription-replace", "sub-a", "不应保存", failedURL); err != nil {
		t.Fatal(err)
	}
	view = waitSubscriptionTask(t, s)
	if view.Succeeded != 0 || view.Failed != 1 || !strings.Contains(view.Error, "保留") {
		t.Fatalf("failed replacement result = %+v", view)
	}
	s.mu.Lock()
	afterFailure := s.profile.clone()
	statusJSON, marshalErr := json.Marshal(s.status())
	s.mu.Unlock()
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if afterFailure.Sources[0].URL != replacementURL ||
		afterFailure.Sources[0].Nodes[1].ID != refreshedNode.ID ||
		afterFailure.Sources[0].Updated != afterRefresh.Sources[0].Updated ||
		afterFailure.Sources[0].Name != "线路 A 新" ||
		afterFailure.Sources[0].LastError != sourceFailureStatus {
		t.Fatalf("failed replacement did not preserve source state: %+v", afterFailure.Sources[0])
	}
	for _, secret := range []string{
		"replacement-secret", "failure-secret", "/new", "/failed", "token=",
	} {
		if bytes.Contains(statusJSON, []byte(secret)) {
			t.Fatalf("status leaked %q: %s", secret, statusJSON)
		}
	}
}

func TestSubscriptionReplaceRejectsSourceChangedDuringFetch(t *testing.T) {
	oldNode := testHTTPNode(t, "旧", 18081)
	newNode := testHTTPNode(t, "新", 18082)
	profile := profileWithSources(t, SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: "https://example.invalid/a", Nodes: []Node{oldNode},
	})
	s := testSubscriptionSupervisor(t, profile)
	started := make(chan string, 1)
	release := make(chan struct{})
	s.subscriptionFetch = func(ctx context.Context, rawURL string) ([]Node, int, error) {
		started <- rawURL
		select {
		case <-release:
			return []Node{newNode}, 0, nil
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	targetURL := "https://example.com/new"
	if err := startSubscriptionAction(t, s, "subscription-replace", "sub-a", "", targetURL); err != nil {
		t.Fatal(err)
	}
	if fetchedURL := <-started; fetchedURL != targetURL {
		t.Fatalf("replace fetched %q, want %q", fetchedURL, targetURL)
	}
	s.mu.Lock()
	s.profile.Sources[0].URL = "https://example.com/changed"
	s.mu.Unlock()
	close(release)
	view := waitSubscriptionTask(t, s)
	if !strings.Contains(view.Error, "订阅链接已变化") {
		t.Fatalf("changed source result = %+v", view)
	}
	s.mu.Lock()
	after := s.profile.clone()
	s.mu.Unlock()
	if after.Sources[0].URL != "https://example.com/changed" ||
		len(after.Sources[0].Nodes) != 1 || after.Sources[0].Nodes[0].ID != oldNode.ID {
		t.Fatalf("rejected replace changed source data: %+v", after.Sources[0])
	}
}

func TestSubscriptionLimitEmptyAndSameNameParsing(t *testing.T) {
	var input strings.Builder
	input.WriteString("proxies:\n")
	for index := range 1501 {
		fmt.Fprintf(&input, "  - {name: node-%d, type: http, server: 127.0.0.1, port: %d}\n", index, 10000+index)
	}
	if _, _, err := parseSubscription([]byte(input.String())); err == nil ||
		!strings.Contains(err.Error(), "1500") {
		t.Fatalf("over-limit subscription result = %v", err)
	}
	for _, raw := range []string{
		"proxies: []\n",
		"proxies:\n  - {type: unsupported, server: 127.0.0.1, port: 1}\n",
		"",
	} {
		if _, _, err := parseSubscription([]byte(raw)); err == nil {
			t.Fatalf("empty or unusable subscription accepted: %q", raw)
		}
	}
	raw := []byte("proxies:\n" +
		"  - {name: same, type: http, server: 127.0.0.1, port: 18081}\n" +
		"  - {name: same, type: http, server: 127.0.0.1, port: 18082}\n")
	nodes, _, err := parseSubscription(raw)
	if err != nil || len(nodes) != 2 || nodes[0].ID == nodes[1].ID {
		t.Fatalf("same-name different-identity parse = %+v, %v", nodes, err)
	}
}

func TestSubscriptionSourceLimitUsesMergedNodeIDs(t *testing.T) {
	nodes := testHTTPNodes(t, "共享", 20000, 900)
	first := SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: "https://example.com/a", Nodes: append([]Node(nil), nodes[:700]...),
	}
	second := SubscriptionSource{
		ID: "sub-b", Name: "线路 B", URL: "https://example.com/b", Nodes: append([]Node(nil), nodes...),
	}
	if len(first.Nodes)+len(second.Nodes) != 1600 {
		t.Fatal("limit fixture must contain 1600 cached nodes")
	}
	p := profileWithSources(t, first, second)
	if len(p.Nodes) != 900 {
		t.Fatalf("merged node count = %d, want 900", len(p.Nodes))
	}
	rawAggregate := defaultProfile()
	rawAggregate.Sources = []SubscriptionSource{
		{ID: "sub-a", Name: "线路 A", URL: "https://example.com/a", Nodes: append([]Node(nil), first.Nodes...)},
		{ID: "sub-b", Name: "线路 B", URL: "https://example.com/b", Nodes: append([]Node(nil), second.Nodes...)},
	}
	rawAggregate.Nodes = append(append([]Node(nil), first.Nodes...), second.Nodes...)
	if err := rawAggregate.validate(); err != nil {
		t.Fatalf("raw 1600-node aggregate rejected before deduplication: %v", err)
	}
	if len(rawAggregate.Nodes) != 900 {
		t.Fatalf("raw aggregate was not deduplicated: %d", len(rawAggregate.Nodes))
	}

	all := testHTTPNodes(t, "超限", 30000, 1501)
	over := defaultProfile()
	over.Sources = []SubscriptionSource{
		{ID: "sub-a", Name: "线路 A", URL: "https://example.com/a", Nodes: append([]Node(nil), all[:1500]...)},
		{ID: "sub-b", Name: "线路 B", URL: "https://example.com/b", Nodes: append([]Node(nil), all[1:]...)},
	}
	if err := over.validate(); err == nil || !strings.Contains(err.Error(), "1500") {
		t.Fatalf("1501 merged nodes result = %v", err)
	}

	oneOver := defaultProfile()
	oneOver.Sources = []SubscriptionSource{{
		ID: "sub-a", Name: "线路 A", URL: "https://example.com/a", Nodes: all,
	}}
	if err := oneOver.validate(); err == nil || !strings.Contains(err.Error(), "1500") {
		t.Fatalf("1501 source nodes result = %v", err)
	}
}

func TestProfileUpgradePreservesBytesAndCanonicalizesSourceFailure(t *testing.T) {
	nodes := testHTTPNodes(t, "升级", 40000, 80)
	p := defaultProfile()
	p.Sources = []SubscriptionSource{
		{ID: "sub-a", Name: "线路 A", URL: "https://example.com/a", Nodes: append([]Node(nil), nodes[:40]...)},
		{ID: "sub-b", Name: "线路 B", URL: "https://example.com/b", Nodes: append([]Node(nil), nodes[40:]...)},
	}
	p.Sources[1].LastError = "token=must-not-leak at https://private.invalid/path"
	p.syncSubscriptionAggregate()
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	before := sha256.Sum256(raw)
	loaded, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(afterRaw) != before {
		t.Fatal("loading the 80-node source profile rewrote the file")
	}
	if len(loaded.Nodes) != 80 || len(loaded.Sources) != 2 ||
		loaded.Sources[1].LastError != sourceFailureStatus {
		t.Fatalf("loaded profile mismatch: %+v", loaded)
	}
	s := &supervisor{files: engineFiles{platform: "openwrt"}, profile: loaded}
	statusJSON, err := json.Marshal(s.status())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(statusJSON, []byte("must-not-leak")) ||
		bytes.Contains(statusJSON, []byte("private.invalid")) ||
		!bytes.Contains(statusJSON, []byte(sourceFailureStatus)) {
		t.Fatalf("source failure status was not canonicalized: %s", statusJSON)
	}
}

func TestOpenWrtSubscriptionPartialFailureAndSafeStatus(t *testing.T) {
	aOld := testHTTPNode(t, "A 旧", 18081)
	aNew := testHTTPNode(t, "A 新", 18091)
	bOld := testHTTPNode(t, "B 旧", 18082)
	sourceA := newMutableSubscriptionServer(t, aNew)
	sourceB := newMutableSubscriptionServer(t, bOld)
	defer sourceB.setFailure(true)
	sourceB.setFailure(true)
	profile := profileWithSources(t,
		SubscriptionSource{
			ID: "sub-a", Name: "线路 A", URL: sourceA.server.URL + "/sub?token=source-a-secret",
			Nodes: []Node{aOld}, Updated: "2026-12-01T10:00:00+08:00",
		},
		SubscriptionSource{
			ID: "sub-b", Name: "线路 B", URL: sourceB.server.URL + "/sub?token=source-b-secret",
			Nodes: []Node{bOld}, Updated: "2026-12-02T10:00:00+08:00",
		},
	)
	s := testSubscriptionSupervisor(t, profile)
	if err := startSubscriptionAction(t, s, "subscription-update-all", "", "", ""); err != nil {
		t.Fatal(err)
	}
	view := waitSubscriptionTask(t, s)
	if view.Failed != 1 || view.Succeeded != 1 || !strings.Contains(view.Error, "1 条") {
		t.Fatalf("partial task result = %+v", view)
	}

	s.mu.Lock()
	got := s.status()
	profileAfter := s.profile.clone()
	s.mu.Unlock()
	byID := make(map[string]SubscriptionSource)
	for _, source := range profileAfter.Sources {
		byID[source.ID] = source
	}
	if len(byID["sub-a"].Nodes) != 1 || byID["sub-a"].Nodes[0].ID != aNew.ID ||
		byID["sub-a"].Updated == "2026-12-01T10:00:00+08:00" || byID["sub-a"].LastError != "" {
		t.Fatalf("source A was not updated: %+v", byID["sub-a"])
	}
	if len(byID["sub-b"].Nodes) != 1 || byID["sub-b"].Nodes[0].ID != bOld.ID ||
		byID["sub-b"].Updated != "2026-12-02T10:00:00+08:00" ||
		byID["sub-b"].LastError != sourceFailureStatus {
		t.Fatalf("failed source did not preserve nodes/time: %+v", byID["sub-b"])
	}
	if len(got.Nodes) != 2 || len(got.Sources) != 2 || !got.Sources[1].Failed {
		t.Fatalf("status aggregate mismatch: %+v", got)
	}
	statusJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"source-a-secret", "source-b-secret", "/sub", "token=", "must-not-leak"} {
		if bytes.Contains(statusJSON, []byte(secret)) {
			t.Fatalf("status leaked %q: %s", secret, statusJSON)
		}
	}
	logs := strings.Join(got.Logs, "\n")
	for _, secret := range []string{"source-a-secret", "source-b-secret", "must-not-leak", "/sub"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("business log leaked %q:\n%s", secret, logs)
		}
	}
	info, err := os.Stat(filepath.Join(s.files.state, "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("profile mode = %o, want 600", info.Mode().Perm())
	}
	stored, err := os.ReadFile(filepath.Join(s.files.state, "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stored, []byte("source-a-secret")) || !bytes.Contains(stored, []byte("subscription_sources")) {
		t.Fatal("private profile did not persist source links")
	}
}

func TestSubscriptionCancelConcurrentSettingsAndOldAction(t *testing.T) {
	old := testHTTPNode(t, "旧节点", 18081)
	updated := testHTTPNode(t, "新节点", 18091)
	sourceServer := newMutableSubscriptionServer(t, updated)
	profile := profileWithSources(t, SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: sourceServer.server.URL + "/sub?token=secret",
		Nodes: []Node{old}, Updated: "2026-12-01T10:00:00+08:00",
	})
	s := testSubscriptionSupervisor(t, profile)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.subscriptionFetch = func(ctx context.Context, rawURL string) ([]Node, int, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return []Node{updated}, 0, nil
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	if err := startSubscriptionAction(t, s, "subscription-update-all", "", "", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("subscription fetch did not start")
	}
	s.mu.Lock()
	if err := s.mutate(context.Background(), changes{Action: "engine", Engine: "sing-box"}); err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	s.mu.Unlock()
	close(release)
	waitSubscriptionTask(t, s)
	s.mu.Lock()
	if s.profile.Engine != "sing-box" || s.profile.Nodes[0].ID != updated.ID {
		s.mu.Unlock()
		t.Fatalf("concurrent setting was lost: %+v", s.profile)
	}
	s.mu.Unlock()

	blocking := testSubscriptionSupervisor(t, profileWithSources(t, SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: sourceServer.server.URL + "/sub?token=secret",
		Nodes: []Node{old}, Updated: "2026-12-01T10:00:00+08:00",
	}))
	blocking.subscriptionFetch = func(ctx context.Context, rawURL string) ([]Node, int, error) {
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	if err := startSubscriptionAction(t, blocking, "subscription-update-all", "", "", ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	blocking.mu.Lock()
	if err := blocking.cancelSubscriptionTaskLocked(); err != nil {
		blocking.mu.Unlock()
		t.Fatal(err)
	}
	blocking.mu.Unlock()
	cancelled := waitSubscriptionTask(t, blocking)
	if !cancelled.Cancelled {
		t.Fatalf("cancel result = %+v", cancelled)
	}
	blocking.mu.Lock()
	if blocking.profile.Nodes[0].ID != old.ID {
		blocking.mu.Unlock()
		t.Fatal("cancelled update replaced old nodes")
	}
	blocking.mu.Unlock()

	legacy := defaultProfile()
	legacy.URL = sourceServer.server.URL + "/sub?token=old-api"
	legacy.Nodes = []Node{old}
	legacy.Updated = "2026-12-01T10:00:00+08:00"
	legacySupervisor := &supervisor{
		files: engineFiles{platform: "linux", state: t.TempDir()}, profile: legacy,
		configCheck: func(p Profile) (string, error) {
			return filepath.Join(t.TempDir(), "engine-"+p.Engine+".conf"), nil
		},
	}
	legacySupervisor.mu.Lock()
	err := legacySupervisor.mutate(context.Background(), changes{Action: "subscription"})
	legacySupervisor.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if legacySupervisor.profile.Nodes[0].ID != updated.ID ||
		legacySupervisor.profile.URL != legacy.URL {
		t.Fatalf("old action semantics changed: %+v", legacySupervisor.profile)
	}
}

func TestOpenWrtLegacySubscriptionActionIsSynchronousFirstSource(t *testing.T) {
	firstOld := testHTTPNode(t, "第一旧", 18081)
	firstNew := testHTTPNode(t, "第一新", 18091)
	refreshed := testHTTPNode(t, "刷新", 18092)
	other := testHTTPNode(t, "第二", 18082)
	profile := profileWithSources(t,
		SubscriptionSource{
			ID: "sub-a", Name: "线路 A", URL: "https://example.invalid/a",
			Nodes: []Node{firstOld}, Updated: "2026-12-01T10:00:00+08:00",
		},
		SubscriptionSource{
			ID: "sub-b", Name: "线路 B", URL: "https://example.invalid/b",
			Nodes: []Node{other}, Updated: "2026-12-02T10:00:00+08:00",
		},
	)
	profile.Selected = map[string]string{mainGroup: other.ID, "AI 服务": firstOld.ID}
	profile.tidySubscriptionSelection()
	s := testSubscriptionSupervisor(t, profile)
	targetURL := "https://example.com/replacement?token=legacy-secret"
	var fetched []string
	s.subscriptionFetch = func(ctx context.Context, rawURL string) ([]Node, int, error) {
		fetched = append(fetched, rawURL)
		if len(fetched) == 1 {
			return []Node{firstNew}, 0, nil
		}
		return []Node{refreshed}, 0, nil
	}

	s.mu.Lock()
	err := s.mutate(context.Background(), changes{Action: "subscription", URL: targetURL})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if s.subscriptionTask != nil {
		t.Fatal("legacy action started a background task")
	}
	if len(fetched) != 1 || fetched[0] != targetURL {
		t.Fatalf("legacy replace fetched %+v", fetched)
	}
	if s.profile.Sources[0].URL != targetURL ||
		s.profile.Sources[0].Nodes[0].ID != firstNew.ID ||
		s.profile.Sources[1].URL != "https://example.invalid/b" ||
		s.profile.Sources[1].Nodes[0].ID != other.ID {
		t.Fatalf("legacy replace result = %+v", s.profile.Sources)
	}
	if s.profile.Selected[mainGroup] != other.ID {
		t.Fatalf("legacy replace selections = %+v", s.profile.Selected)
	}
	if _, found := s.profile.Selected["AI 服务"]; found {
		t.Fatalf("legacy replace retained a removed node selection: %+v", s.profile.Selected)
	}

	s.mu.Lock()
	err = s.mutate(context.Background(), changes{Action: "subscription"})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(fetched) != 2 || fetched[1] != targetURL {
		t.Fatalf("empty legacy refresh fetched %+v", fetched)
	}
	if s.profile.Sources[0].Nodes[0].ID != refreshed.ID ||
		s.profile.Sources[1].Nodes[0].ID != other.ID {
		t.Fatalf("empty legacy refresh result = %+v", s.profile.Sources)
	}

	s.mu.Lock()
	err = s.mutate(context.Background(), changes{Action: "subscription", URL: "https://example.invalid/b"})
	s.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("legacy duplicate result = %v", err)
	}

	s.subscriptionFetch = func(ctx context.Context, rawURL string) ([]Node, int, error) {
		return nil, 0, errors.New("upstream token=must-not-leak")
	}
	before := s.profile.clone()
	s.mu.Lock()
	err = s.mutate(context.Background(), changes{Action: "subscription"})
	s.mu.Unlock()
	if err == nil {
		t.Fatal("legacy refresh failure succeeded")
	}
	if !reflect.DeepEqual(s.profile.Sources, before.Sources) ||
		!reflect.DeepEqual(s.profile.Selected, before.Selected) {
		t.Fatalf("legacy refresh failure changed profile: before=%+v after=%+v", before, s.profile)
	}
}

func TestSubscriptionSourceLimitAndLastNodeDeleteGuard(t *testing.T) {
	sources := make([]SubscriptionSource, 0, maxSubscriptionSources)
	for index := range maxSubscriptionSources {
		node := testHTTPNode(t, fmt.Sprintf("node-%d", index), 18000+index)
		sources = append(sources, SubscriptionSource{
			ID: fmt.Sprintf("sub-%d", index), Name: fmt.Sprintf("线路 %d", index),
			URL: fmt.Sprintf("https://example.com/%d", index), Nodes: []Node{node},
		})
	}
	s := testSubscriptionSupervisor(t, profileWithSources(t, sources...))
	if err := startSubscriptionAction(t, s, "subscription-add", "", "超限", "https://example.com/extra"); err == nil ||
		!strings.Contains(err.Error(), "12") {
		t.Fatalf("source limit result = %v", err)
	}

	one := defaultProfile()
	one.Nodes = []Node{testHTTPNode(t, "唯一节点", 18081)}
	lastSource := SubscriptionSource{
		ID: "sub-a", Name: "唯一", URL: "https://example.com/one", Nodes: one.Nodes,
	}
	single := testSubscriptionSupervisor(t, profileWithSources(t, lastSource))
	single.current = &child{done: make(chan struct{})}
	single.mu.Lock()
	err := single.mutate(context.Background(), changes{Action: "subscription-delete", ID: "sub-a"})
	single.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "先停止代理") {
		t.Fatalf("running last-source delete result = %v", err)
	}
	if len(single.profile.Sources) != 1 {
		t.Fatal("rejected delete changed the profile")
	}
	unsupported := testSubscriptionSupervisor(t, profileWithSources(t, lastSource))
	unsupported.files.platform = "linux"
	unsupported.mu.Lock()
	err = unsupported.mutate(context.Background(), changes{Action: "subscription-delete", ID: "sub-a"})
	unsupported.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "不支持多订阅") {
		t.Fatalf("non-OpenWrt delete result = %v", err)
	}
	if len(unsupported.profile.Sources) != 1 {
		t.Fatal("non-OpenWrt delete changed the profile")
	}
	single.mu.Lock()
	single.current = nil
	err = single.mutate(context.Background(), changes{Action: "subscription-delete", ID: "sub-a"})
	single.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(single.profile.Sources) != 0 || len(single.profile.Nodes) != 0 || single.profile.URL != "" {
		t.Fatalf("stopped last-source delete result = %+v", single.profile)
	}
}

func TestSubscriptionTaskRejectsConcurrentWrites(t *testing.T) {
	node := testHTTPNode(t, "节点", 18081)
	source := newMutableSubscriptionServer(t, node)
	s := testSubscriptionSupervisor(t, profileWithSources(t, SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: source.server.URL + "/sub", Nodes: []Node{node},
	}))
	gate := make(chan struct{})
	s.subscriptionFetch = func(ctx context.Context, rawURL string) ([]Node, int, error) {
		select {
		case <-gate:
			return []Node{node}, 0, nil
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	if err := startSubscriptionAction(t, s, "subscription-update-all", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := startSubscriptionAction(t, s, "subscription-add", "", "第二条", "https://example.com/two"); err == nil ||
		!strings.Contains(err.Error(), "正在更新") {
		t.Fatalf("concurrent source task result = %v", err)
	}
	close(gate)
	waitSubscriptionTask(t, s)
}

func TestSubscriptionFetchErrorDoesNotExposeTransportDetail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "token=secret-value at /private", http.StatusBadGateway)
	}))
	defer server.Close()
	node := testHTTPNode(t, "节点", 18081)
	s := testSubscriptionSupervisor(t, profileWithSources(t, SubscriptionSource{
		ID: "sub-a", Name: "线路 A", URL: server.URL + "/sub?token=secret-value", Nodes: []Node{node},
	}))
	if err := startSubscriptionAction(t, s, "subscription-update-all", "", "", ""); err != nil {
		t.Fatal(err)
	}
	waitSubscriptionTask(t, s)
	s.mu.Lock()
	raw, err := json.Marshal(s.status())
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("secret-value")) || bytes.Contains(raw, []byte("/private")) ||
		bytes.Contains(raw, []byte("HTTP 502")) {
		t.Fatalf("transport detail leaked: %s", raw)
	}
	if !bytes.Contains(raw, []byte(sourceFailureStatus)) {
		t.Fatalf("safe source failure status missing: %s", raw)
	}
}

func TestNodeIDStableAcrossNameChange(t *testing.T) {
	node := testHTTPNode(t, "A", 18081)
	renamed := node
	renamed.Name = "B"
	if err := renamed.validate(); err != nil {
		t.Fatal(err)
	}
	if node.ID != renamed.ID {
		t.Fatalf("node ID depends on name: %s %s", node.ID, renamed.ID)
	}
}

func TestSubscriptionAggregateValidationAfterReload(t *testing.T) {
	nodeA := testHTTPNode(t, "A", 18081)
	nodeB := testHTTPNode(t, "B", 18082)
	profile := profileWithSources(t,
		SubscriptionSource{ID: "sub-a", Name: "A", URL: "https://example.com/a", Nodes: []Node{nodeA}},
		SubscriptionSource{ID: "sub-b", Name: "B", URL: "https://example.com/b", Nodes: []Node{nodeB}},
	)
	profile.Engine = "sing-box"
	profile.Mode = "global"
	profile.LAN = true
	profile.Clients = "192.168.50.20"
	profile.LANScope = "all"
	profile.Selected = map[string]string{mainGroup: nodeA.ID, "AI 服务": nodeB.ID}
	profile.Custom = []Rule{{Type: "domain", Value: "custom.example", Outbound: "DIRECT"}}
	if err := profile.validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Sources) != 2 || len(reloaded.Nodes) != 2 ||
		reloaded.Sources[0].ID != "sub-a" || reloaded.Sources[1].ID != "sub-b" {
		t.Fatalf("multi-source reload mismatch: %+v", reloaded)
	}
	if reloaded.Engine != "sing-box" || reloaded.Mode != "global" || !reloaded.LAN ||
		reloaded.Clients != "192.168.50.20" || reloaded.LANScope != "all" ||
		reloaded.Selected[mainGroup] != nodeA.ID || reloaded.Selected["AI 服务"] != nodeB.ID ||
		len(reloaded.Custom) != 1 || reloaded.Custom[0].Value != "custom.example" {
		t.Fatalf("multi-source settings did not survive reload: %+v", reloaded)
	}
	changed := reloaded.clone()
	changed.Mode = "bogus"
	if err := changed.validate(); err == nil {
		t.Fatal("invalid reloaded mode accepted")
	}
}

func TestSubscriptionFormatErrorClassification(t *testing.T) {
	err := errors.New("subscription server failed")
	if sourceFailureStatus == "" || safeFailureMessage(err) == "" {
		t.Fatal("failure classification is empty")
	}
}

func TestSubscriptionGenericFallbackForLoopbackOnly(t *testing.T) {
	const local = "proxies: [{name: notice, type: ss, server: 127.0.0.1, port: 1080, cipher: aes-128-gcm, password: fixture}]"
	const remote = "socks5://proxy.example.test:1080#remote"
	tests := []struct {
		name, primary, generic, wantServer string
		wantGeneric                        int32
	}{
		{"prefer remote generic", local, remote, "proxy.example.test", 1},
		{"recover from HTML response", "<html><p>Sign in</p></html>", remote, "proxy.example.test", 1},
		{"keep intended local on empty fallback", local, "proxies: []", "127.0.0.1", 1},
		{"keep remote Clash profile", "proxies: [{name: remote, type: socks5, server: primary.example.test, port: 1080}]", remote, "primary.example.test", 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var genericRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.UserAgent(), "Clash/") {
					_, _ = fmt.Fprint(w, test.primary)
					return
				}
				genericRequests.Add(1)
				_, _ = fmt.Fprint(w, test.generic)
			}))
			defer server.Close()
			nodes, _, err := subscription(context.Background(), server.URL)
			if err != nil || len(nodes) != 1 || nodes[0].Server != test.wantServer {
				t.Fatalf("unexpected result: %v, %v", nodes, err)
			}
			if got := genericRequests.Load(); got != test.wantGeneric {
				t.Fatalf("generic requests = %d, want %d", got, test.wantGeneric)
			}
		})
	}
}

func TestSubscriptionRecognizesBodyFormats(t *testing.T) {
	const uri = "socks5://proxy.example.test:1080#relay"
	const yamlContent = "proxies:\n  - {name: relay, type: socks5, server: proxy.example.test, port: 1080}"
	for _, test := range []struct {
		name, body string
	}{
		{"Clash YAML with BOM", "\ufeff" + yamlContent},
		{"Clash JSON", `{"proxies":[{"name":"relay","type":"socks5","server":"proxy.example.test","port":1080}]}`},
		{"plain node links", "\n" + uri + "\r\n"},
		{"Base64 node links", base64.StdEncoding.EncodeToString([]byte(uri))},
		{"URL-safe Base64 Clash", base64.RawURLEncoding.EncodeToString([]byte(yamlContent))},
	} {
		t.Run(test.name, func(t *testing.T) {
			nodes, skipped, err := parseSubscription([]byte(test.body))
			if err != nil || len(nodes) != 1 || skipped != 0 || nodes[0].Server != "proxy.example.test" {
				t.Fatalf("recognized %d nodes (%d skipped), error = %v", len(nodes), skipped, err)
			}
		})
	}
	if _, _, err := parseSubscription([]byte("<html>\nhttps://example.test/login\n</html>")); !errors.Is(err, errSubscriptionPage) {
		t.Fatalf("HTML response treated as nodes: %v", err)
	}
}
