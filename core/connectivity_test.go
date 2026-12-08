package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFixedSiteConnectivityIDs(t *testing.T) {
	for _, id := range []string{"site-baidu", "site-google", "site-github"} {
		if !validDelayID(id) {
			t.Fatalf("fixed site ID rejected: %s", id)
		}
		if _, ok := siteConnectivityTargetByID(id); !ok {
			t.Fatalf("fixed site target missing: %s", id)
		}
	}
	for _, id := range []string{
		"", "https://example.com/", "site-example", "n-0000000000000000000g",
		"n-000000000000000000001",
	} {
		if validDelayID(id) {
			t.Fatalf("untrusted delay ID accepted: %q", id)
		}
	}
}

func connectProxy(t *testing.T, targetAddress string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		connects.Add(1)
		upstream, err := net.Dial("tcp", targetAddress)
		if err != nil {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			upstream.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		client, buffered, err := hijacker.Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			client.Close()
			upstream.Close()
			return
		}
		if err := buffered.Flush(); err != nil {
			client.Close()
			upstream.Close()
			return
		}
		go func() {
			_, _ = io.Copy(upstream, client)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}))
	t.Cleanup(proxy.Close)
	return proxy, &connects
}

func TestSiteConnectivityUsesConnectTLSAndNoCookies(t *testing.T) {
	var requests atomic.Int32
	targetServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if cookie := r.Header.Get("Cookie"); cookie != "" {
			t.Errorf("connectivity test leaked cookie: %s", cookie)
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(targetServer.Close)
	proxy, connects := connectProxy(t, strings.TrimPrefix(targetServer.URL, "https://"))
	roots := x509.NewCertPool()
	roots.AddCert(targetServer.Certificate())
	target := siteConnectivityTarget{
		ID: "site-test", Label: "测试", URL: targetServer.URL + "/generate_204",
	}
	result, err := performSiteConnectivity(
		context.Background(), strings.TrimPrefix(proxy.URL, "http://"), target, roots,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Reachable || result.HTTPStatus != http.StatusTooManyRequests ||
		result.Delay < 1 || connects.Load() != 1 || requests.Load() != 1 {
		t.Fatalf("unexpected CONNECT result: %+v connects=%d requests=%d",
			result, connects.Load(), requests.Load())
	}
}

func TestSiteConnectivityDoesNotFollowRedirects(t *testing.T) {
	var requests atomic.Int32
	targetServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/redirected", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(targetServer.Close)
	proxy, _ := connectProxy(t, strings.TrimPrefix(targetServer.URL, "https://"))
	roots := x509.NewCertPool()
	roots.AddCert(targetServer.Certificate())
	result, err := performSiteConnectivity(
		context.Background(), strings.TrimPrefix(proxy.URL, "http://"),
		siteConnectivityTarget{ID: "site-test", URL: targetServer.URL + "/start"}, roots,
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.HTTPStatus != http.StatusFound || requests.Load() != 1 {
		t.Fatalf("redirect was followed: status=%d requests=%d", result.HTTPStatus, requests.Load())
	}
}

func TestSiteConnectivityKeepsTLSVerification(t *testing.T) {
	targetServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(targetServer.Close)
	proxy, _ := connectProxy(t, strings.TrimPrefix(targetServer.URL, "https://"))
	_, err := performSiteConnectivity(
		context.Background(), strings.TrimPrefix(proxy.URL, "http://"),
		siteConnectivityTarget{ID: "site-test", URL: targetServer.URL}, nil,
	)
	if err == nil || !strings.Contains(err.Error(), "TLS 证书校验失败") {
		t.Fatalf("untrusted TLS certificate was not rejected: %v", err)
	}
}

func TestSiteConnectivityRequiresRunningProxyAndDiscardsCoreChange(t *testing.T) {
	s := &supervisor{files: engineFiles{platform: "openwrt"}}
	if _, err := s.siteConnectivity(context.Background(), "site-baidu"); err == nil ||
		!strings.Contains(err.Error(), "代理未运行") {
		t.Fatalf("stopped proxy error = %v", err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	s.current = &child{done: make(chan struct{})}
	s.coreReady = true
	s.siteProbe = func(context.Context, siteConnectivityTarget) (siteConnectivityResult, error) {
		close(started)
		<-release
		return siteConnectivityResult{ID: "site-baidu", Reachable: true}, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.siteConnectivity(context.Background(), "site-baidu")
		done <- err
	}()
	<-started
	s.mu.Lock()
	s.coreGeneration++
	s.mu.Unlock()
	close(release)
	if err := <-done; err == nil || !strings.Contains(err.Error(), "代理核心已切换") {
		t.Fatalf("stale core result was not discarded: %v", err)
	}
}

func TestSiteConnectivityHandlerAndRPCUseFixedID(t *testing.T) {
	state := t.TempDir()
	key := strings.Repeat("c", 64)
	if err := os.WriteFile(filepath.Join(state, "session.key"), []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &supervisor{
		files:     engineFiles{platform: "openwrt", state: state},
		current:   &child{done: make(chan struct{})},
		coreReady: true,
		client:    http.DefaultClient,
		siteProbe: func(context.Context, siteConnectivityTarget) (siteConnectivityResult, error) {
			return siteConnectivityResult{
				ID: "site-google", Label: "Google", Target: "https://www.google.com/generate_204",
				Reachable: true, HTTPStatus: http.StatusForbidden, Delay: 17,
			}, nil
		},
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	panel := listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: s.handler(panel, key, func() {})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	req, err := http.NewRequest(http.MethodGet, "http://"+panel+"/api/delay?id=site-google", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result siteConnectivityResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || result.HTTPStatus != http.StatusForbidden || result.Delay != 17 {
		t.Fatalf("GET site connectivity reply = %d %+v", resp.StatusCode, result)
	}

	rpcRequest := `{"method":"delay","id":"site-google"}`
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
	if _, err := stdin.WriteString(rpcRequest); err != nil {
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
	raw, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.HTTPStatus != http.StatusForbidden {
		t.Fatalf("RPC site connectivity reply %q: %v", raw, err)
	}
}

func TestSiteConnectivityProxyFailuresAreBounded(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = performSiteConnectivity(
		ctx, address,
		siteConnectivityTarget{ID: "site-test", URL: "https://www.google.com/generate_204"}, nil,
	)
	if err == nil || !strings.Contains(err.Error(), "代理未运行") {
		t.Fatalf("closed proxy error = %v", err)
	}
	if !strings.Contains(fmt.Sprint(err), "代理未运行") {
		t.Fatalf("unexpected proxy failure: %v", err)
	}
}
