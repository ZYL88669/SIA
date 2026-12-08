package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	failoverCandidateConcurrency = 4
	failoverDefaultInterval      = 20 * time.Second
	failoverMinimumInterval      = 200 * time.Millisecond
	failoverMaximumInterval      = 5 * time.Minute
	failoverNoCandidateBackoff   = 2 * time.Minute
	periodicTestDefaultMinutes   = 20
	periodicTestMaximumMinutes   = int64((1<<63 - 1) / 60_000_000_000)
)

type FailoverConfig struct {
	Enabled bool     `json:"enabled,omitempty"`
	Scope   string   `json:"scope,omitempty"`
	NodeIDs []string `json:"node_ids,omitempty"`
}

type PeriodicTestConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	Minutes int  `json:"minutes,omitempty"`
}

type failoverView struct {
	Enabled        bool     `json:"enabled"`
	Scope          string   `json:"scope"`
	NodeIDs        []string `json:"node_ids"`
	CandidateCount int      `json:"candidate_count"`
}

type periodicTestView struct {
	Enabled      bool   `json:"enabled"`
	Minutes      int    `json:"minutes"`
	LastRun      string `json:"last_run,omitempty"`
	LastSelected string `json:"last_selected,omitempty"`
}

type failoverCycle struct {
	generation       uint64
	revision         uint64
	current          string
	candidates       []string
	periodic         bool
	periodicInterval time.Duration
}

type failoverRuntimeState struct {
	generation        uint64
	revision          uint64
	current           string
	failures          int
	noCandidateLogged bool
}

type failoverOutcome struct {
	switched    bool
	recovered   bool
	noCandidate bool
	stale       bool
}

type periodicSchedule struct {
	active     bool
	generation uint64
	revision   uint64
	current    string
	next       time.Time
}

type failoverMonitorCadence struct {
	active     bool
	generation uint64
	revision   uint64
	current    string
	next       time.Time
}

func periodicTestDuration(minutes int) time.Duration {
	if minutes <= 0 {
		minutes = periodicTestDefaultMinutes
	}
	if int64(minutes) > periodicTestMaximumMinutes {
		minutes = int(periodicTestMaximumMinutes)
	}
	return time.Duration(minutes) * time.Minute
}

func (schedule *periodicSchedule) reset() {
	*schedule = periodicSchedule{}
}

func (schedule *periodicSchedule) sync(cycle failoverCycle, enabled bool, now time.Time) bool {
	if !enabled {
		schedule.reset()
		return false
	}
	if schedule.active && schedule.generation == cycle.generation &&
		schedule.revision == cycle.revision && schedule.current == cycle.current {
		return false
	}
	schedule.active = true
	schedule.generation = cycle.generation
	schedule.revision = cycle.revision
	schedule.current = cycle.current
	schedule.next = now.Add(cycle.periodicInterval)
	return true
}

func (schedule *periodicSchedule) due(now time.Time) bool {
	return schedule.active && !now.Before(schedule.next)
}

func (schedule *periodicSchedule) advance(now time.Time, interval time.Duration) {
	if interval <= 0 {
		interval = time.Duration(periodicTestDefaultMinutes) * time.Minute
	}
	schedule.next = now.Add(interval)
}

func (cadence *failoverMonitorCadence) reset() {
	*cadence = failoverMonitorCadence{}
}

func (cadence *failoverMonitorCadence) sync(
	cycle failoverCycle, enabled bool, interval time.Duration, now time.Time,
) bool {
	if !enabled {
		cadence.reset()
		return false
	}
	if cadence.active && cadence.generation == cycle.generation &&
		cadence.revision == cycle.revision && cadence.current == cycle.current {
		return false
	}
	cadence.active = true
	cadence.generation = cycle.generation
	cadence.revision = cycle.revision
	cadence.current = cycle.current
	cadence.next = now.Add(interval)
	return true
}

func (cadence *failoverMonitorCadence) due(now time.Time) bool {
	return cadence.active && !now.Before(cadence.next)
}

func (cadence *failoverMonitorCadence) advance(now time.Time, interval time.Duration) {
	cadence.next = now.Add(interval)
}

func (cadence *failoverMonitorCadence) deferTo(deadline time.Time) {
	if cadence.active && deadline.After(cadence.next) {
		cadence.next = deadline
	}
}

func (p *Profile) normalizeFailover() {
	scope := strings.ToLower(strings.TrimSpace(p.Failover.Scope))
	if scope != "specific" {
		scope = "all"
	}
	p.Failover.Scope = scope
	if p.Failover.NodeIDs == nil {
		p.Failover.NodeIDs = make([]string, 0)
	}
	available := make(map[string]bool, len(p.Nodes))
	for _, node := range p.Nodes {
		available[node.ID] = true
	}
	seen := make(map[string]bool, len(p.Failover.NodeIDs))
	nodeIDs := make([]string, 0, len(p.Failover.NodeIDs))
	for _, id := range p.Failover.NodeIDs {
		if available[id] && !seen[id] {
			seen[id] = true
			nodeIDs = append(nodeIDs, id)
		}
	}
	p.Failover.NodeIDs = nodeIDs
}

func (p Profile) mainNodeID() string {
	selected := p.Selected[mainGroup]
	for _, node := range p.Nodes {
		if node.ID == selected {
			return selected
		}
	}
	if len(p.Nodes) > 0 {
		return p.Nodes[0].ID
	}
	return ""
}

func (p Profile) failoverCandidates() []string {
	if p.Failover.Scope != "specific" {
		ids := make([]string, 0, len(p.Nodes))
		for _, node := range p.Nodes {
			ids = append(ids, node.ID)
		}
		return ids
	}
	allowed := make(map[string]bool, len(p.Failover.NodeIDs))
	for _, id := range p.Failover.NodeIDs {
		allowed[id] = true
	}
	ids := make([]string, 0, len(p.Failover.NodeIDs))
	for _, node := range p.Nodes {
		if allowed[node.ID] {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

func (p Profile) failoverStatus() failoverView {
	return failoverView{
		Enabled: p.Failover.Enabled, Scope: p.Failover.Scope,
		NodeIDs:        append([]string(nil), p.Failover.NodeIDs...),
		CandidateCount: len(p.failoverCandidates()),
	}
}

func (state *failoverRuntimeState) reset(cycle failoverCycle) {
	if state.generation == cycle.generation && state.revision == cycle.revision &&
		state.current == cycle.current {
		return
	}
	state.generation = cycle.generation
	state.revision = cycle.revision
	state.current = cycle.current
	state.failures = 0
	state.noCandidateLogged = false
}

func (s *supervisor) failoverCycle() (failoverCycle, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !supportsFullDashboard(s.files.platform) || !s.runningLocked() || !s.coreReady ||
		s.profile.Mode == "direct" || !s.profile.Failover.Enabled {
		return failoverCycle{}, false
	}
	current := s.profile.mainNodeID()
	if current == "" {
		return failoverCycle{}, false
	}
	return failoverCycle{
		generation: s.coreGeneration, revision: s.failoverRevision, current: current,
		candidates: s.profile.failoverCandidates(), periodic: s.profile.Periodic.Enabled,
		periodicInterval: periodicTestDuration(s.profile.Periodic.Minutes),
	}, true
}

func (s *supervisor) failoverCycleCurrent(cycle failoverCycle) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return supportsFullDashboard(s.files.platform) && s.runningLocked() && s.coreReady &&
		s.profile.Mode != "direct" && s.profile.Failover.Enabled &&
		s.coreGeneration == cycle.generation && s.failoverRevision == cycle.revision &&
		s.profile.mainNodeID() == cycle.current
}

func (s *supervisor) probeFailoverNode(ctx context.Context, id string) (int, error) {
	if s.failoverProbe != nil {
		return s.failoverProbe(ctx, id)
	}
	return s.probeBatchNode(ctx, id)
}

func (s *supervisor) probeFailoverCandidates(ctx context.Context, candidates []string) map[string]int {
	type result struct {
		id    string
		delay int
		ok    bool
	}
	jobs := make(chan string, len(candidates))
	results := make(chan result, len(candidates))
	for _, id := range candidates {
		jobs <- id
	}
	close(jobs)
	var wait sync.WaitGroup
	workers := min(len(candidates), failoverCandidateConcurrency)
	wait.Add(workers)
	for range workers {
		go func() {
			defer wait.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case id, ok := <-jobs:
					if !ok {
						return
					}
					delay, err := s.probeFailoverNode(ctx, id)
					select {
					case results <- result{id: id, delay: delay, ok: err == nil && delay > 0}:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
	wait.Wait()
	close(results)
	delays := make(map[string]int)
	for item := range results {
		if item.ok {
			delays[item.id] = item.delay
		}
	}
	return delays
}

func stableFastestCandidate(candidates []string, delays map[string]int) (string, int, bool) {
	best := ""
	bestDelay := 0
	for _, id := range candidates {
		delay, ok := delays[id]
		if !ok || delay <= 0 {
			continue
		}
		if best == "" || delay < bestDelay {
			best, bestDelay = id, delay
		}
	}
	return best, bestDelay, best != ""
}

func (s *supervisor) evaluatePeriodicTest(ctx context.Context, cycle failoverCycle) failoverOutcome {
	if len(cycle.candidates) == 0 {
		s.note("定时测速没有候选节点，已保留当前出口")
		s.recordPeriodicRun(cycle.current)
		return failoverOutcome{noCandidate: true}
	}
	delays := s.probeFailoverCandidates(ctx, cycle.candidates)
	if ctx.Err() != nil {
		return failoverOutcome{}
	}
	if !s.failoverCycleCurrent(cycle) {
		return failoverOutcome{stale: true}
	}
	best, delay, found := stableFastestCandidate(cycle.candidates, delays)
	if !found {
		s.note("定时测速没有可用节点，已保留当前出口")
		s.recordPeriodicRun(cycle.current)
		return failoverOutcome{noCandidate: true}
	}
	if best == cycle.current {
		s.recordPeriodicRun(best)
		s.note("定时测速完成 · 当前节点仍最快 · " + s.nodeNameSnapshot(best) +
			" · " + strconv.Itoa(delay) + " ms")
		return failoverOutcome{}
	}
	if err := s.switchFailoverCandidate(ctx, cycle, best); err != nil {
		return failoverOutcome{}
	}
	s.recordPeriodicRun(best)
	s.note("定时择优完成 · " + strconv.Itoa(len(cycle.candidates)) + " 个节点 · " +
		s.nodeNameSnapshot(best) + " · " + strconv.Itoa(delay) + " ms")
	return failoverOutcome{switched: true}
}

func (s *supervisor) recordPeriodicRun(selected string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.periodicLastRun = time.Now()
	s.periodicLastSelected = selected
}

func (s *supervisor) periodicStatus() periodicTestView {
	view := periodicTestView{
		Enabled: supportsFullDashboard(s.files.platform) && s.profile.periodicEffective(),
		Minutes: s.profile.Periodic.Minutes,
	}
	if s.periodicLastSelected != "" {
		view.LastSelected = s.profileNodeName(s.periodicLastSelected)
	}
	if !s.periodicLastRun.IsZero() {
		view.LastRun = s.periodicLastRun.Format(time.RFC3339)
	}
	return view
}

func (p Profile) periodicEffective() bool {
	return p.Failover.Enabled && p.Mode != "direct" && p.Periodic.Enabled
}

func (s *supervisor) evaluateFailover(ctx context.Context, state *failoverRuntimeState) failoverOutcome {
	cycle, ok := s.failoverCycle()
	if !ok {
		state.failures = 0
		state.noCandidateLogged = false
		return failoverOutcome{}
	}
	state.reset(cycle)

	if _, err := s.probeFailoverNode(ctx, cycle.current); err == nil {
		recovered := state.failures > 0
		state.failures = 0
		state.noCandidateLogged = false
		if recovered {
			s.note("当前节点已恢复，保留现有出口")
		}
		return failoverOutcome{recovered: recovered}
	}
	if ctx.Err() != nil {
		return failoverOutcome{}
	}
	state.failures++
	if state.failures < 2 {
		return failoverOutcome{}
	}
	if !s.failoverCycleCurrent(cycle) {
		return failoverOutcome{stale: true}
	}

	candidates := make([]string, 0, len(cycle.candidates))
	for _, id := range cycle.candidates {
		if id != cycle.current {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		s.logNoFailoverCandidate(state)
		return failoverOutcome{noCandidate: true}
	}
	delays := s.probeFailoverCandidates(ctx, candidates)
	if ctx.Err() != nil {
		return failoverOutcome{}
	}
	if !s.failoverCycleCurrent(cycle) {
		return failoverOutcome{stale: true}
	}

	// A failed probe can recover during the batch. Keep the current selector
	// whenever it responds again before any switch is attempted.
	if _, err := s.probeFailoverNode(ctx, cycle.current); err == nil {
		state.failures = 0
		state.noCandidateLogged = false
		s.note("当前节点已恢复，保留现有出口")
		return failoverOutcome{recovered: true}
	}
	if ctx.Err() != nil {
		return failoverOutcome{}
	}
	best, _, found := stableFastestCandidate(candidates, delays)
	if !found {
		s.logNoFailoverCandidate(state)
		return failoverOutcome{noCandidate: true}
	}
	if err := s.switchFailoverCandidate(ctx, cycle, best); err != nil {
		return failoverOutcome{}
	}
	state.failures = 0
	state.noCandidateLogged = false
	return failoverOutcome{switched: true}
}

func (s *supervisor) logNoFailoverCandidate(state *failoverRuntimeState) {
	if state.noCandidateLogged {
		return
	}
	state.noCandidateLogged = true
	s.note("自动切换没有可用候选节点，已保留当前节点")
}

func (s *supervisor) switchFailoverCandidate(parent context.Context, cycle failoverCycle, candidate string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !supportsFullDashboard(s.files.platform) || !s.runningLocked() || !s.coreReady ||
		s.profile.Mode == "direct" || !s.profile.Failover.Enabled ||
		s.coreGeneration != cycle.generation || s.failoverRevision != cycle.revision ||
		s.profile.mainNodeID() != cycle.current {
		return errors.New("自动切换已取消")
	}
	if !containsString(cycle.candidates, candidate) || !s.profileNodeExists(candidate) {
		return errors.New("自动切换候选节点已变化")
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	previous := cycle.current
	previousName := s.profileNodeName(previous)
	if err := s.setCoreSelectorLocked(ctx, mainGroup, candidate); err != nil {
		if s.restoreCoreSelectorLocked(previous) {
			s.note("自动切换失败，已恢复原节点 · " + safeFailureMessage(err))
		} else {
			s.note("自动切换失败，恢复原节点未确认，请手动选择节点 · " + safeFailureMessage(err))
		}
		return err
	}

	next := s.profile.clone()
	next.Selected[mainGroup] = candidate
	if err := s.saveFailoverProfile(next); err != nil {
		if s.restoreCoreSelectorLocked(previous) {
			s.note("自动切换保存失败，已恢复原节点")
		} else {
			s.note("自动切换保存失败，恢复原节点未确认，请手动选择节点")
		}
		return err
	}
	s.profile = next
	s.failoverRevision++
	s.wakeFailoverMonitor()
	s.note("自动切换节点 · " + previousName + " → " + s.profileNodeName(candidate))
	return nil
}

func (s *supervisor) saveFailoverProfile(profile Profile) error {
	if s.failoverSave != nil {
		return s.failoverSave(s.profilePath(), profile)
	}
	return saveProfile(s.profilePath(), profile)
}

func (s *supervisor) setCoreSelectorLocked(ctx context.Context, selector, target string) error {
	payload, _ := json.Marshal(map[string]string{"name": target})
	if err := s.coreRequest(ctx, "PUT", "/proxies/"+escapePath(selector), payload, nil); err != nil {
		return err
	}
	var reply struct {
		Now string `json:"now"`
	}
	if err := s.coreRequest(ctx, "GET", "/proxies/"+escapePath(selector), nil, &reply); err != nil {
		return err
	}
	if reply.Now != target {
		return errors.New("核心出口切换未生效")
	}
	return nil
}

func (s *supervisor) restoreCoreSelectorLocked(target string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for range 3 {
		if s.setCoreSelectorLocked(ctx, mainGroup, target) == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(120 * time.Millisecond):
		}
	}
	return false
}

func (s *supervisor) profileNodeExists(id string) bool {
	for _, node := range s.profile.Nodes {
		if node.ID == id {
			return true
		}
	}
	return false
}

func (s *supervisor) profileNodeName(id string) string {
	for _, node := range s.profile.Nodes {
		if node.ID == id {
			return node.Name
		}
	}
	return id
}

func (s *supervisor) nodeNameSnapshot(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.profileNodeName(id)
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func escapePath(value string) string {
	return url.PathEscape(value)
}

func failoverIntervalFromEnvironment() time.Duration {
	raw := strings.TrimSpace(os.Getenv("SIA_FAILOVER_INTERVAL"))
	if raw == "" {
		return failoverDefaultInterval
	}
	interval, err := time.ParseDuration(raw)
	if err != nil {
		if seconds, parseErr := strconv.Atoi(raw); parseErr == nil {
			interval = time.Duration(seconds) * time.Second
		} else {
			return failoverDefaultInterval
		}
	}
	if interval < failoverMinimumInterval {
		return failoverMinimumInterval
	}
	if interval > failoverMaximumInterval {
		return failoverMaximumInterval
	}
	return interval
}

func (s *supervisor) startFailoverMonitor(ctx context.Context) {
	interval := failoverIntervalFromEnvironment()
	if s.monitorWake == nil {
		s.monitorWake = make(chan struct{}, 1)
	}
	go func() {
		runtime := failoverRuntimeState{}
		monitorCadence := failoverMonitorCadence{}
		periodic := periodicSchedule{}
		var retryAfter time.Time
		for {
			now := time.Now()
			cycle, active := s.failoverCycle()
			if !active {
				runtime = failoverRuntimeState{}
				monitorCadence.reset()
				periodic.reset()
				retryAfter = time.Time{}
			} else {
				if monitorCadence.sync(cycle, true, interval, now) {
					retryAfter = time.Time{}
				}
				periodic.sync(cycle, cycle.periodic, now)
				switch {
				case periodic.due(now):
					s.evaluatePeriodicTest(ctx, cycle)
					periodic.advance(time.Now(), cycle.periodicInterval)
				case monitorCadence.due(now) && !now.Before(retryAfter):
					outcome := s.evaluateFailover(ctx, &runtime)
					if outcome.noCandidate {
						retryAfter = time.Now().Add(max(failoverNoCandidateBackoff, interval*5))
						monitorCadence.deferTo(retryAfter)
					} else if outcome.switched {
						retryAfter = time.Now().Add(2 * interval)
						monitorCadence.deferTo(retryAfter)
					} else {
						monitorCadence.advance(time.Now(), interval)
					}
				}
			}

			wait := interval
			if active {
				wait = monitorCadence.next.Sub(now)
				if periodic.active && periodic.next.Before(monitorCadence.next) {
					wait = periodic.next.Sub(now)
				}
			}
			if wait < time.Millisecond {
				wait = time.Millisecond
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.monitorWake:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				continue
			case <-timer.C:
			}
		}
	}()
}

func (s *supervisor) wakeFailoverMonitor() {
	if s.monitorWake == nil {
		return
	}
	select {
	case s.monitorWake <- struct{}{}:
	default:
	}
}
