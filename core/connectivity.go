package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const siteConnectivityTimeout = 9 * time.Second

type siteConnectivityTarget struct {
	ID    string
	Label string
	URL   string
}

type siteConnectivityResult struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Target     string `json:"target"`
	Reachable  bool   `json:"reachable"`
	HTTPStatus int    `json:"http_status"`
	Delay      int    `json:"delay"`
}

var siteConnectivityTargets = map[string]siteConnectivityTarget{
	"site-baidu": {
		ID: "site-baidu", Label: "百度",
		URL: "https://www.baidu.com/",
	},
	"site-google": {
		ID: "site-google", Label: "Google",
		URL: "https://www.google.com/generate_204",
	},
	"site-github": {
		ID: "site-github", Label: "GitHub",
		URL: "https://github.com/",
	},
}

func siteConnectivityTargetByID(id string) (siteConnectivityTarget, bool) {
	target, ok := siteConnectivityTargets[id]
	return target, ok
}

func validDelayID(id string) bool {
	if _, ok := siteConnectivityTargetByID(id); ok {
		return true
	}
	if !strings.HasPrefix(id, "n-") || len(id) != 22 {
		return false
	}
	for _, character := range id[2:] {
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return true
}

func (s *supervisor) siteConnectivity(ctx context.Context, id string) (siteConnectivityResult, error) {
	target, ok := siteConnectivityTargetByID(id)
	if !ok {
		return siteConnectivityResult{}, errors.New("连接测试目标不存在")
	}
	s.mu.Lock()
	supported := supportsFullDashboard(s.files.platform)
	available := s.runningLocked() && s.coreReady
	generation := s.coreGeneration
	probe := s.siteProbe
	s.mu.Unlock()
	if !supported {
		return siteConnectivityResult{}, errors.New("当前设备不支持连接测试")
	}
	if !available {
		return siteConnectivityResult{}, errors.New("SIA 代理未运行，请先启动代理")
	}
	if probe == nil {
		probe = func(ctx context.Context, target siteConnectivityTarget) (siteConnectivityResult, error) {
			return performSiteConnectivity(ctx, listenAddress(proxyPort), target, nil)
		}
	}
	result, err := probe(ctx, target)
	if err != nil {
		return siteConnectivityResult{}, err
	}
	s.mu.Lock()
	current := supportsFullDashboard(s.files.platform) && s.runningLocked() &&
		s.coreReady && s.coreGeneration == generation
	s.mu.Unlock()
	if !current {
		return siteConnectivityResult{}, errors.New("代理核心已切换，请重新检测")
	}
	return result, nil
}

func newSiteConnectivityClient(
	proxyAddress string, roots *x509.CertPool,
) (*http.Client, *http.Transport) {
	proxyURL := &url.URL{Scheme: "http", Host: proxyAddress}
	transport := &http.Transport{
		Proxy:                 http.ProxyURL(proxyURL),
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: -1}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		TLSHandshakeTimeout:   4 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableKeepAlives:     true,
		DisableCompression:    true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   siteConnectivityTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client, transport
}

func performSiteConnectivity(
	ctx context.Context, proxyAddress string, target siteConnectivityTarget, roots *x509.CertPool,
) (siteConnectivityResult, error) {
	client, transport := newSiteConnectivityClient(proxyAddress, roots)
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		return siteConnectivityResult{}, errors.New("连接测试目标无效")
	}
	request.Header.Set("User-Agent", "SIA/"+version)
	request.Header.Set("Accept", "*/*")
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		return siteConnectivityResult{}, siteConnectivityFailure(err)
	}
	_ = response.Body.Close()
	delay := int(time.Since(started).Milliseconds())
	if delay < 1 {
		delay = 1
	}
	return siteConnectivityResult{
		ID: target.ID, Label: target.Label, Target: target.URL,
		Reachable: true, HTTPStatus: response.StatusCode, Delay: delay,
	}, nil
}

func siteConnectivityFailure(err error) error {
	if errors.Is(err, context.Canceled) {
		return errors.New("连接测试已取消")
	}
	if errors.Is(err, connectionRefused) {
		return errors.New("SIA 代理未运行，请先启动代理")
	}
	var netError net.Error
	if errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netError) && netError.Timeout()) {
		return errors.New("连接测试超时")
	}
	var verificationError *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameError x509.HostnameError
	if errors.As(err, &verificationError) || errors.As(err, &unknownAuthority) ||
		errors.As(err, &hostnameError) || strings.Contains(err.Error(), "failed to verify certificate") {
		return errors.New("TLS 证书校验失败")
	}
	return fmt.Errorf("连接测试失败：%s", safeFailureMessage(err))
}
