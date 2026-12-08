package main

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestBatchSchedulesAllEightyNodes(t *testing.T) {
	nodes := make([]Node, 80)
	for index := range nodes {
		nodes[index] = Node{ID: fmt.Sprintf("n-%020x", index), Name: fmt.Sprintf("node %d", index)}
	}
	entered := make(chan string, len(nodes))
	release := make(chan struct{})
	s := &supervisor{profile: Profile{Nodes: nodes}, current: &child{done: make(chan struct{})}}
	s.batchProbe = func(ctx context.Context, id string) (int, error) {
		entered <- id
		select {
		case <-release:
			return 25, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}

	view := startBatchForTest(t, s)
	if view.Total != 80 {
		t.Fatalf("batch total %d", view.Total)
	}
	s.mu.Lock()
	statusBatch := s.status().Batch
	s.mu.Unlock()
	if statusBatch == nil || statusBatch.ID != view.ID || !statusBatch.Running {
		t.Fatalf("status.batch does not expose the running task: %+v", statusBatch)
	}
	seen := make(map[string]bool, 80)
	for range 80 {
		select {
		case id := <-entered:
			seen[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d of 80 probes were scheduled concurrently", len(seen))
		}
	}
	if !seen[nodes[79].ID] {
		t.Fatal("node outside the selected group was omitted")
	}
	s.mu.Lock()
	second, err := s.startBatchLocked()
	s.mu.Unlock()
	if err != nil || second.ID != view.ID {
		t.Fatalf("batch start is not single-flight: %+v %v", second, err)
	}
	close(release)
	waitForBatch(t, s, view.ID, 80)
	s.mu.Lock()
	final := s.batch.view
	results := append([]batchResult(nil), s.batch.results...)
	s.mu.Unlock()
	if final.Running || final.Done != 80 || final.Revision != 80 || len(results) != 80 {
		t.Fatalf("batch did not retain all results: %+v results=%d", final, len(results))
	}
}

func TestBatchQueuesAllNodesAboveEighty(t *testing.T) {
	nodes := make([]Node, 150)
	for index := range nodes {
		nodes[index] = Node{ID: fmt.Sprintf("n-%020x", index), Name: fmt.Sprintf("node %d", index)}
	}
	entered := make(chan string, len(nodes))
	release := make(chan struct{})
	s := &supervisor{profile: Profile{Nodes: nodes}, current: &child{done: make(chan struct{})}}
	s.batchProbe = func(ctx context.Context, id string) (int, error) {
		entered <- id
		select {
		case <-release:
			return 42, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}

	view := startBatchForTest(t, s)
	if view.Total != len(nodes) {
		t.Fatalf("batch total %d, want %d", view.Total, len(nodes))
	}
	for range batchConcurrency {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatalf("fewer than %d probes were dispatched concurrently", batchConcurrency)
		}
	}
	select {
	case id := <-entered:
		t.Fatalf("probe %s started before a concurrency slot was free", id)
	case <-time.After(150 * time.Millisecond):
	}

	close(release)
	waitForBatch(t, s, view.ID, len(nodes))
	s.mu.Lock()
	final := s.batch.view
	results := len(s.batch.results)
	s.mu.Unlock()
	if final.Running || final.Done != len(nodes) || final.Revision != len(nodes) ||
		results != len(nodes) {
		t.Fatalf("queued batch did not complete every node: %+v results=%d", final, results)
	}
}

func TestBatchFailureKeepsNullDelay(t *testing.T) {
	s := &supervisor{
		profile: Profile{Nodes: []Node{{ID: "n-00000000000000000001"}}},
		current: &child{done: make(chan struct{})},
	}
	s.batchProbe = func(context.Context, string) (int, error) {
		return 0, context.DeadlineExceeded
	}
	view := startBatchForTest(t, s)
	waitForBatch(t, s, view.ID, 1)
	reply, err := s.waitBatch(context.Background(), view.ID, "")
	if err != nil || reply.Running || len(reply.Results) != 1 {
		t.Fatalf("failed batch reply wrong: %+v %v", reply, err)
	}
	if reply.Results[0].Delay != nil || !reply.Results[0].Failed {
		t.Fatalf("failed result must use null delay: %+v", reply.Results[0])
	}
}

func TestBatchLongPollWakesPerResult(t *testing.T) {
	nodes := []Node{{ID: "n-00000000000000000001"}, {ID: "n-00000000000000000002"}}
	entered := make(chan string, len(nodes))
	gates := map[string]chan struct{}{
		nodes[0].ID: make(chan struct{}),
		nodes[1].ID: make(chan struct{}),
	}
	s := &supervisor{profile: Profile{Nodes: nodes}, current: &child{done: make(chan struct{})}}
	s.batchProbe = func(ctx context.Context, id string) (int, error) {
		entered <- id
		select {
		case <-gates[id]:
			return 31, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	view := startBatchForTest(t, s)
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("probes were not scheduled")
		}
	}

	type polled struct {
		reply batchReply
		err   error
	}
	firstWait := make(chan polled, 1)
	go func() {
		reply, err := s.waitBatch(context.Background(), view.ID, "")
		firstWait <- polled{reply: reply, err: err}
	}()
	gates[nodes[0].ID] <- struct{}{}
	select {
	case first := <-firstWait:
		if first.err != nil || len(first.reply.Results) != 1 || first.reply.Done != 1 ||
			first.reply.Revision != 1 || !first.reply.Running {
			t.Fatalf("first long poll did not wake with one result: %+v %v", first.reply, first.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first result did not wake long poll")
	}

	secondWait := make(chan polled, 1)
	go func() {
		reply, err := s.waitBatch(context.Background(), view.ID, "1")
		secondWait <- polled{reply: reply, err: err}
	}()
	gates[nodes[1].ID] <- struct{}{}
	select {
	case second := <-secondWait:
		if second.err != nil || len(second.reply.Results) != 1 || second.reply.Done != 2 ||
			second.reply.Revision != 2 || second.reply.Running {
			t.Fatalf("completion long poll wrong: %+v %v", second.reply, second.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("last result did not wake long poll")
	}
}

func TestBatchCancelKeepsCompletedResults(t *testing.T) {
	nodes := []Node{
		{ID: "n-00000000000000000001"}, {ID: "n-00000000000000000002"}, {ID: "n-00000000000000000003"},
	}
	entered := make(chan string, len(nodes))
	gates := map[string]chan struct{}{}
	for _, node := range nodes {
		gates[node.ID] = make(chan struct{})
	}
	s := &supervisor{profile: Profile{Nodes: nodes}, current: &child{done: make(chan struct{})}}
	s.batchProbe = func(ctx context.Context, id string) (int, error) {
		entered <- id
		select {
		case <-gates[id]:
			return 18, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	view := startBatchForTest(t, s)
	for range len(nodes) {
		<-entered
	}
	gates[nodes[0].ID] <- struct{}{}
	waitForBatch(t, s, view.ID, 1)
	s.mu.Lock()
	s.cancelBatchLocked()
	s.mu.Unlock()

	s.mu.Lock()
	stopped := s.batch.view
	s.mu.Unlock()
	if stopped.Running || stopped.Done != 1 || stopped.Revision != 1 {
		t.Fatalf("cancel did not retain completed result: %+v", stopped)
	}
	reply, err := s.waitBatch(context.Background(), view.ID, "")
	if err != nil || reply.Running || reply.Done != 1 || len(reply.Results) != 1 {
		t.Fatalf("canceled result was not retained: %+v %v", reply, err)
	}
	if reply.Results[0].Delay == nil || *reply.Results[0].Delay != 18 || reply.Results[0].Failed {
		t.Fatalf("completed result corrupted on cancel: %+v", reply.Results[0])
	}
}

func startBatchForTest(t *testing.T, s *supervisor) batchView {
	t.Helper()
	s.mu.Lock()
	view, err := s.startBatchLocked()
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func waitForBatch(t *testing.T, s *supervisor, id string, done int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		if s.batch != nil && s.batch.view.ID == id && s.batch.view.Done >= done {
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("batch %s did not reach %d completed results", id, done)
}
