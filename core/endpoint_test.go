package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenWrtTelemetryAndBatchAuthentication(t *testing.T) {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(coreConnectionsSnapshot{
			UploadTotal: "0", DownloadTotal: "0", Connections: []coreConnection{},
		})
	}))
	defer core.Close()
	key := strings.Repeat("a", 64)
	s := &supervisor{
		files: engineFiles{platform: "openwrt"}, client: core.Client(), coreBaseURL: core.URL,
		current: &child{done: make(chan struct{})}, profile: defaultProfile(),
	}
	panel := "127.0.0.1:17680"
	handler := s.handler(panel, key, func() {})

	request := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://"+panel+path, nil)
		req.Host = panel
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	if reply := request("/api/telemetry", ""); reply.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated telemetry returned %d", reply.Code)
	}
	if reply := request("/api/batch?id="+strings.Repeat("0", 18), ""); reply.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated batch returned %d", reply.Code)
	}
	if reply := request("/api/telemetry", key); reply.Code != http.StatusOK {
		t.Fatalf("authenticated telemetry returned %d: %s", reply.Code, reply.Body.String())
	}
	if reply := request("/api/batch?id=bad", key); reply.Code != http.StatusBadRequest {
		t.Fatalf("invalid authenticated batch returned %d", reply.Code)
	}
}

func TestAndroidNodeControlsAndVPNState(t *testing.T) {
	panel, key := "127.0.0.1:17680", strings.Repeat("a", 64)
	profile := defaultProfile()
	profile.Nodes = []Node{testHTTPNode(t, "测试节点", 18081)}
	s := &supervisor{files: engineFiles{platform: "android", state: t.TempDir()}, profile: profile}
	handler := s.handler(panel, key, func() {})
	request := func(method, path, payload, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+panel+path, strings.NewReader(payload))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("X-SIA-Request", "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	for _, path := range []string{"/api/batch?id=bad", "/api/vpn-state"} {
		if reply := request(http.MethodGet, path, "", ""); reply.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated Android endpoint returned %d for %s", reply.Code, path)
		}
	}
	if reply := request(http.MethodGet, "/api/batch?id=bad", "", key); reply.Code != http.StatusBadRequest {
		t.Fatalf("Android batch endpoint is unavailable: %d %s", reply.Code, reply.Body)
	}
	const settings = `{"action":"failover","enabled":true,"scope":"all","periodic_enabled":true,"periodic_minutes":17}`
	if reply := request(http.MethodPost, "/api/change", settings, key); reply.Code != http.StatusOK {
		t.Fatalf("Android failover request rejected: %d %s", reply.Code, reply.Body)
	}
	if got := s.status(); !got.Failover.Enabled || !got.Periodic.Enabled || got.Periodic.Minutes != 17 {
		t.Fatalf("Android failover state incorrect: %+v, %+v", got.Failover, got.Periodic)
	}
	for _, running := range []bool{true, false} {
		childDone := make(chan struct{})
		s.current = &child{done: childDone}
		s.coreReady = true
		if !running {
			close(childDone)
		}
		reply := request(http.MethodGet, "/api/vpn-state", "", key)
		var state map[string]bool
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &state) != nil ||
			len(state) != 1 || state["running"] != running {
			t.Fatalf("Android VPN state after core state change: %d %s", reply.Code, reply.Body)
		}
	}
}
