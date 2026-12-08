package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSubscriptionSources  = 12
	subscriptionWorkers     = 4
	sourceFailureStatus     = "更新失败，已保留原节点"
	sourceCancelledStatus   = "更新已取消"
	sourceUpdatedStatus     = "已更新"
	sourcePendingStatus     = "待更新"
	sourceUpdatingStatus    = "正在更新"
	legacySubscriptionID    = "original"
	legacySubscriptionName  = "原有订阅"
	maxSubscriptionNameSize = 60
)

type SubscriptionSource struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Nodes     []Node `json:"nodes,omitempty"`
	Updated   string `json:"updated,omitempty"`
	Skipped   int    `json:"skipped,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

type subscriptionSourceView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Count   int    `json:"count"`
	Updated string `json:"updated,omitempty"`
	Failed  bool   `json:"failed"`
	Status  string `json:"status"`
}

type subscriptionTaskView struct {
	ID        string   `json:"id"`
	Action    string   `json:"action"`
	Running   bool     `json:"running"`
	Total     int      `json:"total"`
	Done      int      `json:"done"`
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Cancelled bool     `json:"cancelled"`
	Targets   []string `json:"targets"`
	Error     string   `json:"error,omitempty"`
}

type subscriptionFetchJob struct {
	SourceID    string
	URL         string
	OriginalURL string
}

type subscriptionFetchResult struct {
	subscriptionFetchJob
	Nodes   []Node
	Skipped int
	Err     error
}

type subscriptionTask struct {
	view            subscriptionTaskView
	action          string
	name            string
	pendingSourceID string
	jobs            []subscriptionFetchJob
	results         []subscriptionFetchResult
	ctx             context.Context
	cancel          context.CancelFunc
	cancelled       bool
	finished        bool
}

func (p *Profile) prepareSubscriptionSources() {
	if len(p.Sources) != 0 || strings.TrimSpace(p.URL) == "" {
		return
	}
	p.legacy = true
	p.Sources = []SubscriptionSource{{
		ID:      legacySubscriptionID,
		Name:    legacySubscriptionName,
		URL:     p.URL,
		Nodes:   append([]Node(nil), p.Nodes...),
		Updated: p.Updated,
		Skipped: p.Skipped,
	}}
}

func (p *Profile) validateSubscriptionSources() error {
	if len(p.Sources) == 0 {
		return nil
	}
	if len(p.Sources) > maxSubscriptionSources {
		return errors.New("最多可添加 12 条订阅")
	}
	ids := make(map[string]bool, len(p.Sources))
	urls := make(map[string]bool, len(p.Sources))
	nodeIDs := make(map[string]bool)
	for index := range p.Sources {
		source := &p.Sources[index]
		if !validSubscriptionSourceID(source.ID) || ids[source.ID] {
			return errors.New("本地订阅标识无效")
		}
		ids[source.ID] = true
		name, err := cleanSubscriptionSourceName(source.Name)
		if err != nil {
			return err
		}
		source.Name = name
		normalized, err := normalizedSubscriptionURL(source.URL)
		if err != nil {
			if !p.legacy {
				return errors.New("本地订阅链接无效")
			}
			normalized = "legacy:" + source.URL
		}
		if urls[normalized] {
			return errors.New("本地配置包含重复订阅链接")
		}
		urls[normalized] = true
		if source.Skipped < 0 {
			return errors.New("本地订阅跳过数量无效")
		}
		if len(source.Nodes) > 1500 {
			return errors.New("订阅节点超过 1500 个")
		}
		for nodeIndex := range source.Nodes {
			node := &source.Nodes[nodeIndex]
			oldID := node.ID
			if err := node.validate(); err != nil || oldID != node.ID {
				return errors.New("本地订阅节点配置有误，请更新订阅")
			}
			nodeIDs[node.ID] = true
		}
		if source.LastError != "" {
			source.LastError = sourceFailureStatus
		}
	}
	if len(nodeIDs) > 1500 {
		return errors.New("订阅节点超过 1500 个")
	}
	return nil
}

func (p *Profile) syncSubscriptionAggregate() {
	if p.Sources == nil {
		return
	}
	if len(p.Sources) == 0 {
		p.Nodes = nil
		p.URL = ""
		p.Updated = ""
		p.Skipped = 0
		return
	}
	nodes := make([]Node, 0)
	seen := make(map[string]bool)
	skipped := 0
	for _, source := range p.Sources {
		skipped += source.Skipped
		for _, node := range source.Nodes {
			if seen[node.ID] {
				continue
			}
			seen[node.ID] = true
			nodes = append(nodes, node)
		}
	}
	p.Nodes = nodes
	p.Skipped = skipped
	p.URL = p.Sources[0].URL
	p.Updated = p.Sources[0].Updated
}

func (p *Profile) tidySubscriptionSelection() {
	p.syncSubscriptionAggregate()
	p.tidySelection()
}

func (p *Profile) firstSubscriptionSource() (int, *SubscriptionSource) {
	if len(p.Sources) == 0 {
		return -1, nil
	}
	return 0, &p.Sources[0]
}

func (p *Profile) subscriptionSource(id string) (int, *SubscriptionSource) {
	for index := range p.Sources {
		if p.Sources[index].ID == id {
			return index, &p.Sources[index]
		}
	}
	return -1, nil
}

func parseSubscriptionEndpoint(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || len(raw) > 8192 {
		return nil, errors.New("请输入有效的 HTTP 或 HTTPS 订阅链接")
	}
	return u, nil
}

func normalizedSubscriptionURL(raw string) (string, error) {
	u, err := parseSubscriptionEndpoint(raw)
	if err != nil {
		return "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if port == "" {
		if strings.Contains(host, ":") {
			u.Host = "[" + host + "]"
		} else {
			u.Host = host
		}
	} else {
		u.Host = net.JoinHostPort(host, port)
	}
	u.Fragment = ""
	return u.String(), nil
}

func cleanSubscriptionSourceName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("请填写订阅名称")
	}
	if len([]rune(value)) > maxSubscriptionNameSize || strings.ContainsAny(value, "\r\n\t\x00") ||
		strings.Contains(value, "://") || strings.ContainsAny(value, "/\\?#@") || containsLongToken(value) {
		return "", errors.New("订阅名称请使用简短文本")
	}
	return value, nil
}

func validSubscriptionSourceID(value string) bool {
	if value == "" || len(value) > 40 {
		return false
	}
	for _, character := range value {
		if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
			return false
		}
	}
	return true
}

func newSubscriptionTaskID() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", errors.New("无法创建订阅更新任务")
	}
	return "s-" + hex.EncodeToString(raw), nil
}

func newSubscriptionSourceID() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", errors.New("无法创建订阅")
	}
	return "sub-" + hex.EncodeToString(raw), nil
}

func (s *supervisor) startSubscriptionTaskLocked(action, sourceID, name, rawURL string) error {
	if !supportsFullDashboard(s.files.platform) {
		return errors.New("当前设备不支持多订阅")
	}
	if s.subscriptionTask != nil && !s.subscriptionTask.finished {
		return errors.New("订阅正在更新，请稍候")
	}
	p := &s.profile
	p.prepareSubscriptionSources()

	taskAction := action
	var jobs []subscriptionFetchJob
	var pendingSourceID, pendingName string

	switch action {
	case "subscription-update-all":
		if len(p.Sources) == 0 {
			return errors.New("请先添加订阅")
		}
		for _, source := range p.Sources {
			jobs = append(jobs, subscriptionFetchJob{
				SourceID: source.ID, URL: source.URL, OriginalURL: source.URL,
			})
		}
		taskAction = "update-all"
	case "subscription-update", "subscription", "subscription-replace":
		if sourceID == "" && len(p.Sources) > 0 {
			sourceID = p.Sources[0].ID
		}
		index, source := p.subscriptionSource(sourceID)
		if source == nil {
			if action == "subscription" && rawURL != "" {
				return s.startSubscriptionTaskLocked("subscription-add", "", legacySubscriptionName, rawURL)
			}
			if action == "subscription" {
				return errors.New("请先填写订阅链接")
			}
			return errors.New("订阅不存在")
		}
		targetURL := source.URL
		targetName := source.Name
		if rawURL != "" {
			var err error
			targetURL, err = normalizedSubscriptionURL(rawURL)
			if err != nil {
				return err
			}
			if duplicateSubscriptionURL(p.Sources, targetURL, index) {
				return errors.New("该订阅链接已存在")
			}
			taskAction = "replace"
		} else {
			taskAction = "update"
		}
		if name != "" {
			cleaned, err := cleanSubscriptionSourceName(name)
			if err != nil {
				return err
			}
			targetName = cleaned
		}
		pendingSourceID, pendingName = source.ID, targetName
		jobs = []subscriptionFetchJob{{SourceID: source.ID, URL: targetURL, OriginalURL: source.URL}}
	case "subscription-add":
		if len(p.Sources) >= maxSubscriptionSources {
			return errors.New("最多可添加 12 条订阅")
		}
		targetURL, err := normalizedSubscriptionURL(rawURL)
		if err != nil {
			return err
		}
		if duplicateSubscriptionURL(p.Sources, targetURL, -1) {
			return errors.New("该订阅链接已存在")
		}
		if name == "" {
			name = "订阅 " + strconv.Itoa(len(p.Sources)+1)
		}
		targetName, err := cleanSubscriptionSourceName(name)
		if err != nil {
			return err
		}
		pendingSourceID, err = newSubscriptionSourceID()
		if err != nil {
			return err
		}
		pendingName = targetName
		taskAction = "add"
		jobs = []subscriptionFetchJob{{SourceID: pendingSourceID, URL: targetURL}}
	default:
		return errors.New("无法识别此订阅操作")
	}

	id, err := newSubscriptionTaskID()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	targets := make([]string, 0, len(jobs))
	for _, job := range jobs {
		targets = append(targets, job.SourceID)
	}
	task := &subscriptionTask{
		view: subscriptionTaskView{
			ID: id, Action: taskAction, Running: true, Total: len(jobs), Targets: targets,
		},
		action: taskAction, name: pendingName, pendingSourceID: pendingSourceID,
		jobs: jobs, results: make([]subscriptionFetchResult, len(jobs)), ctx: ctx, cancel: cancel,
	}
	s.subscriptionTask = task
	go s.runSubscriptionTask(task)
	return nil
}

func duplicateSubscriptionURL(sources []SubscriptionSource, candidate string, except int) bool {
	for index, source := range sources {
		if index == except {
			continue
		}
		normalized, err := normalizedSubscriptionURL(source.URL)
		if err == nil && normalized == candidate {
			return true
		}
	}
	return false
}

func (s *supervisor) fetchSubscriptionSource(ctx context.Context, rawURL string) ([]Node, int, error) {
	if s.subscriptionFetch != nil {
		return s.subscriptionFetch(ctx, rawURL)
	}
	return subscription(ctx, rawURL)
}

func (s *supervisor) runSubscriptionTask(task *subscriptionTask) {
	jobs := make(chan int)
	var wait sync.WaitGroup
	wait.Add(min(len(task.jobs), subscriptionWorkers))
	for range min(len(task.jobs), subscriptionWorkers) {
		go func() {
			defer wait.Done()
			for index := range jobs {
				job := task.jobs[index]
				nodes, skipped, err := s.fetchSubscriptionSource(task.ctx, job.URL)
				result := subscriptionFetchResult{subscriptionFetchJob: job, Nodes: nodes, Skipped: skipped, Err: err}
				if task.ctx.Err() != nil {
					result.Err = task.ctx.Err()
				}
				s.mu.Lock()
				if s.subscriptionTask == task && !task.finished {
					task.results[index] = result
					task.view.Done++
					if result.Err == nil {
						task.view.Succeeded++
					} else {
						task.view.Failed++
					}
				}
				s.mu.Unlock()
			}
		}()
	}
	for index := range task.jobs {
		jobs <- index
	}
	close(jobs)
	wait.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subscriptionTask != task || task.finished {
		return
	}
	if task.cancelled || task.ctx.Err() != nil {
		task.view.Running = false
		task.view.Cancelled = true
		task.finished = true
		s.noteOpenWrt("订阅更新已取消 · 已保留原配置")
		return
	}
	if err := s.applySubscriptionTaskLocked(task); err != nil {
		task.view.Error = safeFailureMessage(err)
		s.noteOpenWrt("订阅更新未保存 · " + safeFailureMessage(err))
	} else if task.view.Failed > 0 {
		task.view.Error = strconv.Itoa(task.view.Failed) + " 条订阅更新失败，已保留原节点"
		if task.view.Succeeded == 0 {
			task.view.Error = "没有订阅更新成功，已保留原节点"
		}
		s.noteOpenWrt("订阅更新完成 · " + strconv.Itoa(task.view.Succeeded) + " 条成功 · " +
			strconv.Itoa(task.view.Failed) + " 条失败")
	} else {
		s.noteOpenWrt("订阅更新完成 · " + strconv.Itoa(task.view.Succeeded) + " 条成功")
	}
	task.view.Running = false
	task.finished = true
}

func (s *supervisor) applySubscriptionTaskLocked(task *subscriptionTask) error {
	p := s.profile.clone()
	p.prepareSubscriptionSources()
	now := time.Now().Format(time.RFC3339)
	for _, result := range task.results {
		_, source := p.subscriptionSource(result.SourceID)
		if task.action == "add" {
			if result.Err != nil || result.SourceID != task.pendingSourceID {
				continue
			}
			p.Sources = append(p.Sources, SubscriptionSource{
				ID: task.pendingSourceID, Name: task.name, URL: result.URL,
				Nodes: append([]Node(nil), result.Nodes...), Updated: now, Skipped: result.Skipped,
			})
			continue
		}
		if source == nil {
			return errors.New("订阅列表已变化，请重试")
		}
		currentURL, err := normalizedSubscriptionURL(source.URL)
		originalURL, originalErr := normalizedSubscriptionURL(result.OriginalURL)
		if err != nil || originalErr != nil || currentURL != originalURL {
			return errors.New("订阅链接已变化，请重试")
		}
		if result.Err != nil {
			source.LastError = sourceFailureStatus
			continue
		}
		if task.action == "replace" {
			replacementURL, replacementErr := normalizedSubscriptionURL(result.URL)
			if replacementErr != nil {
				return errors.New("订阅链接无效，请重试")
			}
			source.URL = replacementURL
		}
		if task.name != "" && result.SourceID == task.pendingSourceID {
			source.Name = task.name
		}
		source.Nodes = append([]Node(nil), result.Nodes...)
		source.Updated = now
		source.Skipped = result.Skipped
		source.LastError = ""
	}
	if task.view.Succeeded > 0 {
		p.legacy = false
	}
	p.tidySubscriptionSelection()
	if reflect.DeepEqual(s.profile, p) {
		return nil
	}
	return s.change(p)
}

func (s *supervisor) cancelSubscriptionTaskLocked() error {
	if s.subscriptionTask == nil || s.subscriptionTask.finished || !s.subscriptionTask.view.Running {
		return errors.New("没有正在进行的订阅更新")
	}
	s.subscriptionTask.cancelled = true
	s.subscriptionTask.cancel()
	return nil
}

func (s *supervisor) subscriptionTaskViewLocked() *subscriptionTaskView {
	if s.subscriptionTask == nil {
		return nil
	}
	view := s.subscriptionTask.view
	view.Targets = append([]string(nil), view.Targets...)
	return &view
}

func (s *supervisor) subscriptionSourceViewsLocked() []subscriptionSourceView {
	views := make([]subscriptionSourceView, 0, len(s.profile.Sources))
	updating := make(map[string]bool)
	if task := s.subscriptionTask; task != nil && !task.finished && !task.cancelled {
		for _, id := range task.view.Targets {
			updating[id] = true
		}
	}
	for _, source := range s.profile.Sources {
		status := sourcePendingStatus
		if updating[source.ID] {
			status = sourceUpdatingStatus
		} else if source.LastError != "" {
			status = source.LastError
		} else if source.Updated != "" {
			status = sourceUpdatedStatus
		}
		views = append(views, subscriptionSourceView{
			ID: source.ID, Name: source.Name, Count: len(source.Nodes), Updated: source.Updated,
			Failed: source.LastError != "", Status: status,
		})
	}
	return views
}

func (s *supervisor) cancelOpenWrtSubscriptionsLocked() {
	if s.subscriptionTask == nil || s.subscriptionTask.finished {
		return
	}
	s.subscriptionTask.cancelled = true
	s.subscriptionTask.cancel()
}
