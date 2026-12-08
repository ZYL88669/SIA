package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoreReleaseUsesExactPlatformAsset(t *testing.T) {
	tests := []struct {
		engine, platform, arch, tag, asset string
	}{
		{"mihomo", "windows", "amd64", "v1.19.34", "mihomo-windows-amd64-v1-v1.19.34.zip"},
		{"mihomo", "openwrt", "arm64", "v1.19.34", "mihomo-linux-arm64-v1.19.34.gz"},
		{"sing-box", "windows", "amd64", "v1.14.8", "sing-box-1.14.8-windows-amd64.zip"},
		{"sing-box", "openwrt", "arm64", "v1.14.8", "sing-box-1.14.8-linux-arm64-musl.tar.gz"},
	}
	for _, test := range tests {
		t.Run(test.asset, func(t *testing.T) {
			asset := githubAsset{
				Name: test.asset, Size: 1, Digest: "sha256:" + strings.Repeat("0", 64),
				URL: "https://github.com/" + coreRepository(test.engine) + "/releases/download/" + test.tag + "/" + test.asset,
			}
			release := githubCoreRelease{Tag: test.tag, Assets: []githubAsset{{Name: "other-build"}, asset}}
			result, err := selectCoreRelease(release, test.engine, test.platform, test.arch)
			if err != nil || result.tag != test.tag || result.asset.Name != test.asset {
				t.Fatalf("unexpected release: %v, %v", result, err)
			}
			release.Assets[1].Digest = ""
			if _, err := selectCoreRelease(release, test.engine, test.platform, test.arch); err == nil {
				t.Fatal("accepted release with missing SHA-256")
			}
		})
	}
	if newerCoreTag("v1.9.99", "v1.10.0") || !newerCoreTag("v1.10.0", "v1.9.99") {
		t.Fatal("core versions are not ordered numerically")
	}
}

func TestCoreDownloadChecksLengthAndHash(t *testing.T) {
	const content = "release fixture"
	hash := sha256.Sum256([]byte(content))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(content))
	}))
	defer server.Close()
	release := coreRelease{asset: githubAsset{
		URL: server.URL, Size: int64(len(content)), Digest: "sha256:" + hex.EncodeToString(hash[:]),
	}}
	if err := downloadReleaseAsset(context.Background(), release, filepath.Join(t.TempDir(), "ok"), false); err != nil {
		t.Fatal(err)
	}
	release.asset.Size++
	if err := downloadReleaseAsset(context.Background(), release, filepath.Join(t.TempDir(), "partial"), false); err == nil {
		t.Fatal("accepted incomplete download")
	}
	release.asset.Size--
	release.asset.Digest = "sha256:" + strings.Repeat("0", 64)
	if err := downloadReleaseAsset(context.Background(), release, filepath.Join(t.TempDir(), "wrong"), false); err == nil {
		t.Fatal("accepted a SHA-256 mismatch")
	}
}

func TestCoreUpdateKeepsPreviousInstallOnConfigFailure(t *testing.T) {
	state := t.TempDir()
	previous := coreInstall{Tag: "v1.19.34", Folder: "v1.19.34-123"}
	next := coreInstall{Tag: "v1.19.35", Folder: "v1.19.35-456"}
	root := coreInstallRoot(state, "mihomo")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "active.json")
	const original = `{"tag":"v1.19.34","folder":"v1.19.34-123"}`
	if err := os.WriteFile(marker, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	s := supervisor{
		profile: defaultProfile(),
		files:   engineFiles{state: state, coreInstalls: map[string]coreInstall{"mihomo": previous}},
	}
	s.configCheck = func(p Profile) (string, error) {
		if p.Engine != "mihomo" || s.files.coreInstalls["mihomo"] != next {
			t.Fatal("new core was not used for configuration validation")
		}
		return "", errors.New("configuration rejected")
	}
	if err := s.activateCoreUpdateLocked("mihomo", next); err == nil {
		t.Fatal("incompatible core became active")
	}
	raw, err := os.ReadFile(marker)
	if err != nil || s.files.coreInstalls["mihomo"] != previous || string(raw) != original {
		t.Fatal("previous running and persisted core selection was lost")
	}
}
