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
