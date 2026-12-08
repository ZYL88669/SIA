package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRuleLibraryChecksMetadataBeforeSelectedDownload(t *testing.T) {
	commits := map[string]string{"meta": strings.Repeat("a", 40), "sing": strings.Repeat("b", 40)}
	tag := strings.Repeat("c", 64)
	data := []byte{0x28, 0xb5, 0x2f, 0xfd, 't', 'e', 's', 't'}
	counts := map[string]int{}
	var mu sync.Mutex
	request := func(_ context.Context, method, address string) (*http.Response, error) {
		mu.Lock()
		counts[method+" "+address]++
		mu.Unlock()
		for branch, commit := range commits {
			if address == "https://github.com/"+ruleLibraryRepo+"/commits/"+branch+".atom" && method == http.MethodGet {
				body := "<feed><entry><id>tag:github.com,2008:Grit::Commit/" + commit +
					"</id><updated>2026-12-09T03:00:00Z</updated></entry></feed>"
				return &http.Response{Body: io.NopCloser(strings.NewReader(body))}, nil
			}
		}
		if !strings.Contains(address, "/"+commits["meta"]+"/") && !strings.Contains(address, "/"+commits["sing"]+"/") {
			return nil, fmt.Errorf("unpinned rule library asset: %s", address)
		}
		head := make(http.Header)
		head.Set("ETag", `"`+tag+`"`)
		return &http.Response{Header: head, ContentLength: int64(len(data)), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	}
	release, err := fetchRuleLibrary(context.Background(), request)
	if err != nil || !release.valid() || len(counts) != 6 {
		t.Fatalf("rule library metadata check failed: %v (%d requests)", err, len(counts))
	}
	for index := range ruleLibraryAssets {
		if counts[http.MethodHead+" "+release.fileURL(index)] != 1 || counts[http.MethodGet+" "+release.fileURL(index)] != 0 {
			t.Fatal("version check must HEAD the pinned data without downloading it")
		}
	}
	path := filepath.Join(t.TempDir(), "cn-domains.mrs")
	sum, err := downloadLibraryAsset(context.Background(), release.fileURL(0), path, release.Files[0], request)
	if err != nil || !libraryDigest.MatchString(sum) || counts[http.MethodGet+" "+release.fileURL(0)] != 1 {
		t.Fatalf("selected rule file did not download and hash: %v", err)
	}

	changed := release.Files[0]
	changed.ETag = strings.Repeat("d", 64)
	path = filepath.Join(t.TempDir(), "changed.mrs")
	if _, err := downloadLibraryAsset(context.Background(), release.fileURL(0), path, changed, request); err == nil {
		t.Fatal("accepted data that changed after the metadata check")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a failed download must not create its destination")
	}
}

func TestPackagedRuleLibraryFingerprint(t *testing.T) {
	dir := filepath.Join("..", ".build", "geo")
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		t.Skip("rule library build assets not available")
	}
	var release libraryRelease
	if err := json.Unmarshal(bundledRuleLibrary, &release); err != nil || !release.matchesDirectory(dir) {
		t.Fatalf("bundled metadata does not match the packaged rule files: %v", err)
	}
}

func TestRuleLibraryActivationValidatesBothCoresAndRejectsCorruptLocalData(t *testing.T) {
	assets, err := filepath.Abs(filepath.Join("..", ".build", "cores", "linux-amd64"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("Linux amd64 fixture")
	}
	for _, engine := range coreEngines {
		if _, err := os.Stat(filepath.Join(assets, engine)); os.IsNotExist(err) {
			t.Skip("official executable cores not available")
		}
	}

	state := t.TempDir()
	original, err := filepath.Abs(filepath.Join("..", ".build", "geo"))
	if err != nil {
		t.Fatal(err)
	}
	files := engineFiles{platform: "linux", state: state, assets: assets, geoDir: original}
	s := &supervisor{files: files, profile: defaultProfile()}
	s.loadRuleLibrary()
	candidate := s.coreUpdates.rulesInstalled.Release
	candidate.Revisions[0].Updated = candidate.Revisions[0].Updated.Add(time.Hour)
	candidate.Files[0].ETag = strings.Repeat("f", 64)
	dir := filepath.Join(ruleLibraryRoot(state), "edition-1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, asset := range ruleLibraryAssets {
		contents, err := os.ReadFile(filepath.Join(original, asset.name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, asset.name), contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.activateRuleLibraryLocked(context.Background(), libraryInstall{Folder: "edition-1", Release: candidate}); err != nil {
		t.Fatal(err)
	}
	restarted := &supervisor{files: files}
	restarted.loadRuleLibrary()
	if restarted.files.geoDir != dir {
		t.Fatal("verified activation was not restored on the next start")
	}
	if err := os.WriteFile(filepath.Join(dir, ruleLibraryAssets[0].name), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	restarted = &supervisor{files: files}
	restarted.loadRuleLibrary()
	if restarted.files.geoDir != original {
		t.Fatal("corrupt replacement rules must fall back to the bundled rule library")
	}
}

func TestSIAReleaseUsesPlatformInstaller(t *testing.T) {
	for platform, name := range map[string]string{
		"windows": "SIA-0.1.22-Windows-x64-Setup.exe",
		"openwrt": "SIA-0.1.22-OpenWrt-NanoPi-R28S-aarch64_generic.apk",
	} {
		release := githubCoreRelease{Tag: "v0.1.22", Assets: []githubAsset{{
			Name: name, Size: 100, Digest: "sha256:" + strings.Repeat("a", 64),
			URL: "https://github.com/" + siaReleaseRepo + "/releases/download/v0.1.22/" + name,
		}}}
		if selected, err := selectSIARelease(release, platform); err != nil || selected.asset.Name != name {
			t.Fatalf("selected wrong %s installer: %v", platform, err)
		}
		release.Assets[0].URL = "https://example.com/" + name
		if _, err := selectSIARelease(release, platform); err == nil {
			t.Fatalf("accepted an installer URL outside the SIA repository for %s", platform)
		}
	}
}
