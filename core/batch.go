package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	batchConcurrency = 80
	batchPollLimit   = 15 * time.Second
	batchDelayLimit  = 6000
)

type batchView struct {
	ID       string `json:"id"`
	Running  bool   `json:"running"`
	Total    int    `json:"total"`
	Done     int    `json:"done"`
	Revision int    `json:"revision"`
}

type batchResult struct {
	ID     string `json:"id"`
	Delay  *int   `json:"delay"`
	Failed bool   `json:"failed"`
}

type batchReply struct {
	ID       string        `json:"id"`
	Running  bool          `json:"running"`
	Total    int           `json:"total"`
	Done     int           `json:"done"`
	Revision int           `json:"revision"`
	Results  []batchResult `json:"results"`
}

type batchRun struct {
	view       batchView
	ids        []string
	results    []batchResult
	cancel     context.CancelFunc
	ctx        context.Context
	generation uint64
	wake       chan struct{}
	cancelled  bool
	finished   bool
}

func (s *supervisor) startBatchLocked() (batchView, error) {
	if !s.runningLocked() {
		return batchView{}, errors.New("请启动代理后再批量测速")
	}
	if s.batch != nil && s.batch.view.Running {
		return s.batch.view, nil
	}
	total := len(s.profile.Nodes)
	if total == 0 {
		return batchView{}, errors.New("请先导入订阅")
	}
	ids := make([]string, 0, total)
	for _, node := range s.profile.Nodes {
		ids = append(ids, node.ID)
	}
	id, err := newBatchID()
	if err != nil {
		return batchView{}, errors.New("无法创建批量测速任务")
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &batchRun{
		view: batchView{ID: id, Running: true, Total: total},
		ids:  ids, ctx: ctx, cancel: cancel, generation: s.coreGeneration,
		wake: make(chan struct{}),
	}
	s.batch = run
	go s.runBatch(run)
	return run.view, nil
}

func newBatchID() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return "b-" + hex.EncodeToString(raw), nil
}

func (s *supervisor) runBatch(run *batchRun) {
	jobs := make(chan string, len(run.ids))
	for _, id := range run.ids {
		jobs <- id
	}
	close(jobs)
	var wait sync.WaitGroup
	wait.Add(min(len(run.ids), batchConcurrency))
	for range min(len(run.ids), batchConcurrency) {
		go func() {
			defer wait.Done()
			for {
				select {
				case <-run.ctx.Done():
					return
				case id, ok := <-jobs:
					if !ok {
						return
					}
					delay, err := s.probeBatchNode(run.ctx, id)
					if run.ctx.Err() != nil {
						return
					}
					s.recordBatchResult(run, id, delay, err != nil)
				}
			}
		}()
	}
	wait.Wait()
	s.mu.Lock()
	if s.batch == run && run.generation == s.coreGeneration && !run.cancelled && !run.finished {
		run.view.Running = false
		run.finished = true
		s.notifyBatchLocked(run)
	}
	s.mu.Unlock()
}

func (s *supervisor) probeBatchNode(ctx context.Context, id string) (int, error) {
	if s.batchProbe != nil {
		return s.batchProbe(ctx, id)
	}
	query := url.Values{
		"timeout": {strconv.Itoa(batchDelayLimit)},
		"url":     {batchProbeURL()},
	}
	var result struct{ Delay int }
	if err := s.coreRequest(ctx, http.MethodGet, "/proxies/"+url.PathEscape(id)+"/delay?"+query.Encode(), nil, &result); err != nil {
		return 0, err
	}
	if result.Delay <= 0 {
		return 0, errors.New("测速结果无效")
	}
	return result.Delay, nil
}

func batchProbeURL() string {
	const fallback = "https://www.gstatic.com/generate_204"
	raw := strings.TrimSpace(os.Getenv("SIA_FAILOVER_PROBE_URL"))
	if raw == "" {
		return fallback
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil || len(raw) > 2048 {
		return fallback
	}
	return raw
}

func (s *supervisor) recordBatchResult(run *batchRun, id string, delay int, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.batch != run || run.generation != s.coreGeneration || run.cancelled || run.finished || run.ctx.Err() != nil {
		return
	}
	result := batchResult{ID: id, Failed: failed}
	if !failed {
		value := delay
		result.Delay = &value
	}
	run.results = append(run.results, result)
	run.view.Done = len(run.results)
	run.view.Revision = len(run.results)
	if run.view.Done >= run.view.Total {
		run.view.Running = false
		run.finished = true
	}
	s.notifyBatchLocked(run)
}

func (s *supervisor) cancelBatchLocked() {
	if s.batch == nil || !s.batch.view.Running {
		return
	}
	s.batch.cancelled = true
	s.batch.view.Running = false
	s.batch.cancel()
	s.notifyBatchLocked(s.batch)
}

func (s *supervisor) notifyBatchLocked(run *batchRun) {
	close(run.wake)
	run.wake = make(chan struct{})
}

func (s *supervisor) batchViewLocked() *batchView {
	if s.batch == nil {
		return nil
	}
	view := s.batch.view
	return &view
}

func (s *supervisor) waitBatch(ctx context.Context, id, after string) (batchReply, error) {
	if id == "" {
		return batchReply{}, errors.New("批量测速任务不存在")
	}
	offset := 0
	if after != "" {
		value, err := strconv.Atoi(after)
		if err != nil || value < 0 {
			return batchReply{}, errors.New("批量测速进度无效")
		}
		offset = value
	}
	timer := time.NewTimer(batchPollLimit)
	defer timer.Stop()
	for {
		s.mu.Lock()
		run := s.batch
		if run == nil || run.view.ID != id {
			s.mu.Unlock()
			return batchReply{}, errors.New("批量测速任务已结束")
		}
		if offset > len(run.results) {
			s.mu.Unlock()
			return batchReply{}, errors.New("批量测速进度已重置")
		}
		if len(run.results) > offset || !run.view.Running {
			reply := batchReplyFromLocked(run, offset)
			s.mu.Unlock()
			return reply, nil
		}
		wake := run.wake
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return batchReply{}, ctx.Err()
		case <-timer.C:
			s.mu.Lock()
			run = s.batch
			if run == nil || run.view.ID != id || offset > len(run.results) {
				s.mu.Unlock()
				return batchReply{}, errors.New("批量测速任务已重置")
			}
			reply := batchReplyFromLocked(run, offset)
			s.mu.Unlock()
			return reply, nil
		case <-wake:
		}
	}
}

func batchReplyFromLocked(run *batchRun, offset int) batchReply {
	results := append([]batchResult(nil), run.results[offset:]...)
	if results == nil {
		results = make([]batchResult, 0)
	}
	return batchReply{
		ID: run.view.ID, Running: run.view.Running, Total: run.view.Total,
		Done: run.view.Done, Revision: run.view.Revision, Results: results,
	}
}

func validateBatchID(value string) error {
	if len(value) != 18 || value[:2] != "b-" {
		return fmt.Errorf("批量测速任务不存在")
	}
	_, err := hex.DecodeString(value[2:])
	if err != nil {
		return fmt.Errorf("批量测速任务不存在")
	}
	return nil
}
