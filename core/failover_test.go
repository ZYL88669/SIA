package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func failoverTestProfile() Profile {
	return Profile{
		Engine: "mihomo", Mode: "rule", LANScope: "specific",
		Nodes: []Node{
			{ID: "n-00000000000000000001", Name: "同名节点", Kind: "http"},
			{ID: "n-00000000000000000002", Name: "同名节点", Kind: "vless"},
			{ID: "n-00000000000000000003", Name: "范围外节点", Kind: "trojan"},
		},
		Selected: map[string]string{mainGroup: "n-00000000000000000001"},
		Failover: FailoverConfig{
			Enabled: true, Scope: "specific",
			NodeIDs: []string{"n-removed", "n-00000000000000000002", "n-00000000000000000002"},
		},
	}
}

func TestFailoverNormalizationAndStableFastest(t *testing.T) {
	profile := failoverTestProfile()
	profile.normalizeFailover()
	if profile.Failover.Scope != "specific" ||
		len(profile.Failover.NodeIDs) != 1 ||
		profile.Failover.NodeIDs[0] != "n-00000000000000000002" {
		t.Fatalf("candidate intersection or same-name ID handling failed: %+v", profile.Failover)
	}
	candidates := []string{
		"n-00000000000000000002",
		"n-00000000000000000003",
	}
	best, delay, ok := stableFastestCandidate(candidates, map[string]int{
		"n-00000000000000000002": 80,
		"n-00000000000000000003": 80,
	})
	if !ok || best != candidates[0] || delay != 80 {
		t.Fatalf("tie was not resolved by stable node order: %s %d %v", best, delay, ok)
	}
	best, delay, ok = stableFastestCandidate(candidates, map[string]int{
		"n-00000000000000000002": 90,
		"n-00000000000000000003": 20,
	})
	if !ok || best != candidates[1] || delay != 20 {
		t.Fatalf("fastest candidate was not selected: %s %d %v", best, delay, ok)
	}
}

func TestFailoverChangeSavesPeriodicTestWithoutRestartingCore(t *testing.T) {
	node := testHTTPNode(t, "定时设置节点", 18081)
	profile := defaultProfile()
	profile.Nodes = []Node{node}
	profile.Selected = map[string]string{mainGroup: node.ID}
	state := t.TempDir()
	s := &supervisor{
		files:   engineFiles{platform: "openwrt", state: state},
		profile: profile,
		client:  http.DefaultClient,
	}
	enabled := true
	minutes := 45
	err := s.mutate(context.Background(), changes{
		Action: "failover", Enabled: true, Scope: "all",
		PeriodicEnabled: &enabled, PeriodicMinutes: &minutes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !s.profile.Failover.Enabled || !s.profile.Periodic.Enabled ||
		s.profile.Periodic.Minutes != 45 || s.current != nil {
		t.Fatalf("periodic settings were not saved without starting the core: %+v current=%v",
			s.profile.Periodic, s.current)
	}
	raw, err := os.ReadFile(filepath.Join(state, "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved Profile
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Periodic.Enabled || saved.Periodic.Minutes != 45 {
		t.Fatalf("saved periodic settings mismatch: %+v", saved.Periodic)
	}

	disabled := false
	if err := s.mutate(context.Background(), changes{
		Action: "failover", Enabled: false, Scope: "all",
		PeriodicEnabled: &enabled, PeriodicMinutes: &minutes,
	}); err != nil {
		t.Fatal(err)
	}
	if s.profile.Periodic.Enabled {
		t.Fatal("periodic test stayed enabled under disabled failover")
	}

	zero := 0
	if err := s.mutate(context.Background(), changes{
		Action: "failover", Enabled: false, Scope: "all",
		PeriodicEnabled: &disabled, PeriodicMinutes: &zero,
	}); err == nil {
		t.Fatal("zero periodic interval was accepted by change API")
	}
}

func TestOldProfileDefaultsFailoverOffWithoutRewrite(t *testing.T) {
	node := testHTTPNode(t, "旧节点", 18081)
	payload := map[string]any{
		"engine": "mihomo", "mode": "rule", "nodes": []Node{node},
		"selected":  map[string]string{mainGroup: node.ID},
		"lan_scope": "specific", "updated": time.Now().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) {
		t.Fatal("reading a profile without failover rewrote the file")
	}
	if loaded.Failover.Enabled || loaded.Failover.Scope != "all" {
		t.Fatalf("missing failover must default to disabled/all: %+v", loaded.Failover)
	}
	if loaded.Periodic.Enabled || loaded.Periodic.Minutes != periodicTestDefaultMinutes {
		t.Fatalf("missing periodic test must default to disabled/20 minutes: %+v", loaded.Periodic)
	}
}

func TestPeriodicTestValidationAndDurationBounds(t *testing.T) {
	node := testHTTPNode(t, "定时节点", 18081)
	profile := defaultProfile()
	profile.Nodes = []Node{node}
	profile.Selected = map[string]string{mainGroup: node.ID}
	profile.Failover = FailoverConfig{Enabled: true, Scope: "all"}
	if err := profile.validate(); err != nil {
		t.Fatal(err)
	}
	if periodicTestDuration(periodicTestDefaultMinutes) != 20*time.Minute {
		t.Fatal("default periodic interval is not 20 minutes")
	}
	if got := periodicTestDuration(int(periodicTestMaximumMinutes) + 1); got !=
		time.Duration(periodicTestMaximumMinutes)*time.Minute {
		t.Fatalf("duration bound was not enforced: %s", got)
	}
	profile.Periodic.Minutes = 0
	if err := profile.validate(); err != nil || profile.Periodic.Minutes != periodicTestDefaultMinutes {
		t.Fatalf("legacy zero interval was not normalized to 20: %+v %v", profile.Periodic, err)
	}
	profile.Periodic.Minutes = -1
	if err := profile.validate(); err == nil {
		t.Fatal("negative periodic interval was accepted")
	}
	profile.Periodic.Minutes = int(periodicTestMaximumMinutes) + 1
	if err := profile.validate(); err == nil {
		t.Fatal("overflowing periodic interval was accepted")
	}
}

func TestStructuredPeriodicScheduleResetsWithoutNoCandidateBackoff(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	interval := 20 * time.Minute
	cycle := failoverCycle{
		generation: 3, revision: 7, current: "n-current",
		periodic: true, periodicInterval: interval,
	}
	var periodic periodicSchedule
	var cadence failoverMonitorCadence
	if !periodic.sync(cycle, true, t0) || !cadence.sync(cycle, true, 20*time.Second, t0) {
		t.Fatal("first schedule sync must activate both timers")
	}
	if periodic.due(t0.Add(interval - time.Millisecond)) {
		t.Fatal("periodic test became due before its full interval")
	}
	cadence.deferTo(t0.Add(2 * time.Minute))
	if !periodic.due(t0.Add(interval)) {
		t.Fatal("failure no-candidate backoff delayed periodic schedule")
	}

	resetAt := t0.Add(5 * time.Minute)
	cycle.revision++
	if !periodic.sync(cycle, true, resetAt) {
		t.Fatal("revision change did not restart the periodic interval")
	}
	if periodic.due(resetAt.Add(interval - time.Millisecond)) {
		t.Fatal("periodic schedule stayed due before the restarted interval elapsed")
	}
	if !periodic.due(resetAt.Add(interval)) {
		t.Fatal("periodic schedule did not become due at the restarted interval")
	}
	periodic.advance(resetAt.Add(interval), interval)
	if !periodic.due(resetAt.Add(2 * interval)) {
		t.Fatal("periodic schedule did not advance after a run")
	}
	periodic.sync(cycle, false, resetAt.Add(interval))
	if periodic.active {
		t.Fatal("disabled periodic test left an active schedule")
	}
}

type failoverCoreFixture struct {
	t             *testing.T
	mu            sync.Mutex
	now           string
	puts          []string
	delayRequests []string
	failCurrent   bool
	currentCalls  int
	blockReads    int
	failReads     int
	delays        map[string]int
}

func (f *failoverCoreFixture) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
		f.delayRequests = append(f.delayRequests, id)
		if id == "n-00000000000000000001" {
			f.currentCalls++
			if f.failCurrent {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		if id == "n-00000000000000000003" {
			http.Error(w, "outside scope must not be probed", http.StatusBadGateway)
			return
		}
		delay := 40
		if f.delays != nil {
			var ok bool
			delay, ok = f.delays[id]
			if !ok {
				http.Error(w, "probe unavailable", http.StatusBadGateway)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"delay": delay})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		f.now = body.Name
		f.puts = append(f.puts, body.Name)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/proxies/"):
		if f.blockReads > 0 {
			f.blockReads--
			time.Sleep(150 * time.Millisecond)
		}
		if f.failReads > 0 {
			f.failReads--
			http.Error(w, "read unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"now": f.now})
	default:
		http.NotFound(w, r)
	}
}

func newFailoverSupervisor(t *testing.T, fixture *failoverCoreFixture) *supervisor {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	t.Cleanup(server.Close)
	state := t.TempDir()
	s := &supervisor{
		files:       engineFiles{platform: "openwrt", state: state},
		profile:     failoverTestProfile(),
		current:     &child{done: make(chan struct{})},
		coreReady:   true,
		coreBaseURL: server.URL,
		client:      server.Client(),
	}
	s.files.secret = strings.Repeat("a", 64)
	s.profile.normalizeFailover()
	fixture.now = s.profile.mainNodeID()
	return s
}

func TestFailoverSelectsWhitelistedFastestAndPersists(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true}
	s := newFailoverSupervisor(t, fixture)
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)
	outcome := s.evaluateFailover(context.Background(), &runtime)
	if !outcome.switched {
		t.Fatalf("expected automatic switch, got %+v", outcome)
	}
	if got := s.profile.Selected[mainGroup]; got != "n-00000000000000000002" {
		t.Fatalf("saved selection does not follow actual selector: %q", got)
	}
	if fixture.now != "n-00000000000000000002" {
		t.Fatalf("core selector was not changed through PUT: %q", fixture.now)
	}
	if containsString(fixture.delayRequests, "n-00000000000000000003") {
		t.Fatalf("candidate outside configured scope was probed: %v", fixture.delayRequests)
	}
	raw, err := os.ReadFile(filepath.Join(s.files.state, "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"n-00000000000000000002"`) {
		t.Fatalf("automatic selection was not atomically persisted: %s", raw)
	}
}

func TestAndroidFailoverAndScheduledSelection(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true}
	s := newFailoverSupervisor(t, fixture)
	s.files.platform = "android"
	s.profile.Periodic = PeriodicTestConfig{Enabled: true, Minutes: 20}
	state := failoverRuntimeState{}
	first := s.evaluateFailover(context.Background(), &state)
	if first.switched {
		t.Fatal("switched before confirming the failure")
	}
	if second := s.evaluateFailover(context.Background(), &state); !second.switched || fixture.now != s.profile.Nodes[1].ID {
		t.Fatalf("Android did not switch to the allowed node: %+v", second)
	}
	if containsString(fixture.delayRequests, s.profile.Nodes[2].ID) {
		t.Fatal("Android probed a node outside the specified scope")
	}
	fixture.failCurrent = false
	fixture.delays = map[string]int{s.profile.Nodes[0].ID: 24, s.profile.Nodes[1].ID: 150}
	s.profile.Failover.Scope = "all"
	cycle, ok := s.failoverCycle()
	if !ok || !cycle.periodic || cycle.periodicInterval != 20*time.Minute {
		t.Fatalf("Android periodic test is unavailable: %+v", cycle)
	}
	if scheduled := s.evaluatePeriodicTest(context.Background(), cycle); !scheduled.switched || fixture.now != s.profile.Nodes[0].ID {
		t.Fatalf("Android periodic test did not choose the fastest node: %+v", scheduled)
	}
}

func TestFailoverKeepsCurrentWhenItRecoversDuringCandidateProbes(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true}
	s := newFailoverSupervisor(t, fixture)
	currentCalls := 0
	s.failoverProbe = func(ctx context.Context, id string) (int, error) {
		if id == "n-00000000000000000001" {
			currentCalls++
			if currentCalls < 3 {
				return 0, errors.New("temporary failure")
			}
			return 25, nil
		}
		return 40, nil
	}
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)
	outcome := s.evaluateFailover(context.Background(), &runtime)
	if !outcome.recovered || outcome.switched {
		t.Fatalf("recovered current node should avoid a switch: %+v", outcome)
	}
	if len(fixture.puts) != 0 {
		t.Fatalf("selector changed after recovery: %v", fixture.puts)
	}
}

func TestFailoverSaveFailureRestoresSelector(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true}
	s := newFailoverSupervisor(t, fixture)
	s.failoverSave = func(string, Profile) error {
		return errors.New("disk full")
	}
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)
	_ = s.evaluateFailover(context.Background(), &runtime)
	if got := s.profile.Selected[mainGroup]; got != "n-00000000000000000001" {
		t.Fatalf("in-memory selection changed after save failure: %q", got)
	}
	if fixture.now != "n-00000000000000000001" || len(fixture.puts) < 2 ||
		fixture.puts[len(fixture.puts)-1] != "n-00000000000000000001" {
		t.Fatalf("core selector was not restored: now=%q puts=%v", fixture.now, fixture.puts)
	}
	if !strings.Contains(strings.Join(s.diagnostics.snapshot(), "\n"), "已恢复原节点") {
		t.Fatalf("rollback outcome was not logged: %v", s.diagnostics.snapshot())
	}
}

func TestFailoverDiscardsStaleScopeResult(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true}
	s := newFailoverSupervisor(t, fixture)
	s.failoverProbe = func(ctx context.Context, id string) (int, error) {
		if id != "n-00000000000000000001" {
			s.mu.Lock()
			s.failoverRevision++
			s.mu.Unlock()
			return 10, nil
		}
		return 0, errors.New("down")
	}
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)
	outcome := s.evaluateFailover(context.Background(), &runtime)
	if !outcome.stale || outcome.switched || len(fixture.puts) != 0 {
		t.Fatalf("stale probe result was not discarded: %+v %v", outcome, fixture.puts)
	}
}

func TestFailoverNoCandidatePreservesSelection(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true}
	s := newFailoverSupervisor(t, fixture)
	s.failoverProbe = func(ctx context.Context, id string) (int, error) {
		return 0, errors.New("down")
	}
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)
	outcome := s.evaluateFailover(context.Background(), &runtime)
	if !outcome.noCandidate || outcome.switched {
		t.Fatalf("no-candidate outcome wrong: %+v", outcome)
	}
	if s.profile.Selected[mainGroup] != "n-00000000000000000001" || len(fixture.puts) != 0 {
		t.Fatalf("current selection changed without a candidate")
	}
}

func TestPeriodicTestSwitchesFromResponsiveButSlowerCurrent(t *testing.T) {
	fixture := &failoverCoreFixture{
		delays: map[string]int{
			"n-00000000000000000001": 140,
			"n-00000000000000000002": 35,
		},
	}
	s := newFailoverSupervisor(t, fixture)
	s.profile.Failover.NodeIDs = []string{
		"n-00000000000000000001",
		"n-00000000000000000002",
	}
	s.profile.Periodic = PeriodicTestConfig{Enabled: true, Minutes: 20}
	cycle, ok := s.failoverCycle()
	if !ok || !cycle.periodic {
		t.Fatalf("periodic cycle not active: %+v %v", cycle, ok)
	}
	outcome := s.evaluatePeriodicTest(context.Background(), cycle)
	if !outcome.switched || s.profile.Selected[mainGroup] != "n-00000000000000000002" {
		t.Fatalf("periodic optimization did not switch to fastest: %+v %+v", outcome, s.profile.Selected)
	}
	if fixture.now != "n-00000000000000000002" ||
		containsString(fixture.delayRequests, "n-00000000000000000003") {
		t.Fatalf("selector/scope mismatch: now=%q probes=%v", fixture.now, fixture.delayRequests)
	}
	if s.periodicLastSelected != "n-00000000000000000002" || s.periodicLastRun.IsZero() {
		t.Fatalf("periodic result status was not recorded: %+v %s",
			s.periodicLastSelected, s.periodicLastRun)
	}
}

func TestPeriodicTestKeepsFastestCurrentAndPreservesAllFailure(t *testing.T) {
	fixture := &failoverCoreFixture{
		delays: map[string]int{
			"n-00000000000000000001": 25,
			"n-00000000000000000002": 90,
		},
	}
	s := newFailoverSupervisor(t, fixture)
	s.profile.Failover.NodeIDs = []string{
		"n-00000000000000000001",
		"n-00000000000000000002",
	}
	s.profile.Periodic = PeriodicTestConfig{Enabled: true, Minutes: 20}
	cycle, _ := s.failoverCycle()
	if outcome := s.evaluatePeriodicTest(context.Background(), cycle); outcome.switched {
		t.Fatalf("fastest current node was switched: %+v", outcome)
	}
	if len(fixture.puts) != 0 {
		t.Fatalf("selector changed while current was fastest: %v", fixture.puts)
	}

	fixture.delays = map[string]int{}
	cycle, _ = s.failoverCycle()
	outcome := s.evaluatePeriodicTest(context.Background(), cycle)
	if !outcome.noCandidate || outcome.switched {
		t.Fatalf("all-failure periodic outcome wrong: %+v", outcome)
	}
	if s.profile.Selected[mainGroup] != "n-00000000000000000001" ||
		s.periodicLastSelected != "n-00000000000000000001" || len(fixture.puts) != 0 {
		t.Fatalf("all-failure periodic test changed outlet: selected=%q last=%q puts=%v",
			s.profile.Selected[mainGroup], s.periodicLastSelected, fixture.puts)
	}
}

func TestPeriodicTestDiscardsResultAfterScopeChange(t *testing.T) {
	fixture := &failoverCoreFixture{}
	s := newFailoverSupervisor(t, fixture)
	s.profile.Failover.NodeIDs = []string{
		"n-00000000000000000001",
		"n-00000000000000000002",
	}
	s.profile.Periodic = PeriodicTestConfig{Enabled: true, Minutes: 20}
	cycle, _ := s.failoverCycle()
	s.failoverProbe = func(ctx context.Context, id string) (int, error) {
		if id == "n-00000000000000000002" {
			s.mu.Lock()
			s.failoverRevision++
			s.mu.Unlock()
		}
		if id == "n-00000000000000000001" {
			return 100, nil
		}
		return 10, nil
	}
	outcome := s.evaluatePeriodicTest(context.Background(), cycle)
	if !outcome.stale || outcome.switched || len(fixture.puts) != 0 {
		t.Fatalf("stale periodic result was not discarded: %+v %v", outcome, fixture.puts)
	}
}

func TestFailoverPutThenReadTimeoutRestoresWithIndependentContext(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true, blockReads: 1}
	s := newFailoverSupervisor(t, fixture)
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	cycle := failoverCycle{
		generation: s.coreGeneration, revision: s.failoverRevision,
		current: s.profile.mainNodeID(), candidates: s.profile.failoverCandidates(),
	}
	err := s.switchFailoverCandidate(ctx, cycle, "n-00000000000000000002")
	cancel()
	if err == nil || ctx.Err() == nil {
		t.Fatalf("selector read should time out after PUT: %v", err)
	}
	if fixture.now != "n-00000000000000000001" ||
		len(fixture.puts) != 2 || fixture.puts[1] != "n-00000000000000000001" {
		t.Fatalf("independent rollback did not restore original selector: now=%q puts=%v",
			fixture.now, fixture.puts)
	}
	logs := strings.Join(s.diagnostics.snapshot(), "\n")
	if !strings.Contains(logs, "已恢复原节点") {
		t.Fatalf("confirmed rollback was not reported: %s", logs)
	}
}

func TestFailoverRollbackReportsUnconfirmedRestore(t *testing.T) {
	fixture := &failoverCoreFixture{failCurrent: true, blockReads: 1, failReads: 10}
	s := newFailoverSupervisor(t, fixture)
	runtime := failoverRuntimeState{}
	_ = s.evaluateFailover(context.Background(), &runtime)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	cycle := failoverCycle{
		generation: s.coreGeneration, revision: s.failoverRevision,
		current: s.profile.mainNodeID(), candidates: s.profile.failoverCandidates(),
	}
	err := s.switchFailoverCandidate(ctx, cycle, "n-00000000000000000002")
	cancel()
	if err == nil {
		t.Fatal("selector read should fail")
	}
	logs := strings.Join(s.diagnostics.snapshot(), "\n")
	if !strings.Contains(logs, "恢复原节点未确认") ||
		strings.Contains(logs, "已恢复原节点") {
		t.Fatalf("unconfirmed rollback was misreported: %s", logs)
	}
}

func largeFailoverProfile(t *testing.T, count int) Profile {
	t.Helper()
	nodes := testHTTPNodes(t, "请求范围", 20000, count)
	profile := defaultProfile()
	profile.Engine = "mihomo"
	profile.Mode = "rule"
	profile.Nodes = nodes
	profile.Selected = map[string]string{mainGroup: nodes[0].ID}
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	profile.Failover = FailoverConfig{Scope: "all", NodeIDs: ids}
	return profile
}

func failoverChangeBody(t *testing.T, profile Profile) []byte {
	t.Helper()
	raw, err := json.Marshal(changes{
		Action: "failover", Enabled: true, Scope: "specific", NodeIDs: profile.Failover.NodeIDs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= 32<<10 || len(raw) > authenticatedPayloadLimit {
		t.Fatalf("fixture payload size = %d, want 32 KiB < size <= 64 KiB", len(raw))
	}
	return raw
}

func TestAuthenticatedChangeAccepts1500NodeScope(t *testing.T) {
	profile := largeFailoverProfile(t, 1500)
	state := t.TempDir()
	s := &supervisor{
		files:   engineFiles{platform: "openwrt", state: state},
		profile: profile,
		client:  http.DefaultClient,
	}
	panel := "127.0.0.1:17680"
	key := strings.Repeat("a", 64)
	handler := s.handler(panel, key, func() {})
	payload := failoverChangeBody(t, profile)
	req := httptest.NewRequest(http.MethodPost, "http://"+panel+"/api/change", strings.NewReader(string(payload)))
	req.Host = panel
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-SIA-Request", "1")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("1500-node scope returned %d: %s", recorder.Code, recorder.Body.String())
	}
	var reply status
	if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Failover.CandidateCount != 1500 || len(reply.Failover.NodeIDs) != 1500 {
		t.Fatalf("saved failover scope = %+v", reply.Failover)
	}
}

func TestRPCChangeAccepts1499NodeScope(t *testing.T) {
	profile := largeFailoverProfile(t, 1499)
	state := t.TempDir()
	key := strings.Repeat("b", 64)
	if err := os.WriteFile(filepath.Join(state, "session.key"), []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &supervisor{
		files:   engineFiles{platform: "openwrt", state: state},
		profile: profile,
		client:  http.DefaultClient,
	}
	panel := listener.Addr().String()
	server := &http.Server{Handler: s.handler(panel, key, func() {})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
	})
	port := listener.Addr().(*net.TCPAddr).Port

	inner := failoverChangeBody(t, profile)
	outer, err := json.Marshal(map[string]any{
		"method": "change",
		"body":   map[string]any{"body": json.RawMessage(inner)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(outer) <= 32<<10 || len(outer) > authenticatedPayloadLimit {
		t.Fatalf("RPC payload size = %d, want 32 KiB < size <= 64 KiB", len(outer))
	}
	stdin, err := os.CreateTemp(t.TempDir(), "rpc-stdin")
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := os.CreateTemp(t.TempDir(), "rpc-stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer stdout.Close()
	if _, err := stdin.Write(outer); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdin, stdout
	rpcErr := routeRPC(options{platform: "openwrt", state: state, port: port})
	os.Stdin, os.Stdout = oldStdin, oldStdout
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if _, err := stdout.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatal(err)
	}
	var statusReply status
	if err := json.Unmarshal(reply, &statusReply); err != nil {
		t.Fatalf("invalid RPC response %q: %v", reply, err)
	}
	if statusReply.Failover.CandidateCount != 1499 || len(statusReply.Failover.NodeIDs) != 1499 {
		t.Fatalf("saved RPC failover scope = %+v; response=%s", statusReply.Failover, reply)
	}
}

func TestStoppedCoreConfigurationChangeIsValidated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX engine script")
	}
	state := t.TempDir()
	assets := t.TempDir()
	marker := filepath.Join(assets, "checked")
	engine := filepath.Join(assets, "mihomo")
	script := "#!/bin/sh\nprintf checked >> '" + marker + "'\n"
	if err := os.WriteFile(engine, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	node := testHTTPNode(t, "停止状态节点", 18081)
	profile := defaultProfile()
	profile.Engine = "mihomo"
	profile.Mode = "rule"
	profile.Nodes = []Node{node}
	profile.Selected = map[string]string{mainGroup: node.ID}
	s := &supervisor{
		files:   engineFiles{platform: "linux", state: state, assets: assets, geoDir: assets},
		profile: profile,
		client:  http.DefaultClient,
	}

	metadataOnly := profile.clone()
	metadataOnly.Updated = time.Now().Add(time.Minute).Format(time.RFC3339)
	metadataOnly.Nodes[0].Name = "仅显示名称变化"
	metadataOnly.Selected = map[string]string{mainGroup: metadataOnly.Nodes[0].ID}
	metadataOnly.Failover = FailoverConfig{
		Enabled: true, Scope: "specific", NodeIDs: []string{metadataOnly.Nodes[0].ID},
	}
	metadataOnly.Periodic = PeriodicTestConfig{Enabled: true, Minutes: 45}
	if err := s.change(metadataOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("metadata-only change ran core validation: %v", err)
	}

	configChanged := metadataOnly.clone()
	configChanged.Mode = "global"
	if err := s.change(configChanged); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "checked" {
		t.Fatalf("stopped core config was not validated: marker=%q err=%v", data, err)
	}
}
