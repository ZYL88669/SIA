package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAndroidReleaseManifestMatchesExactAPK(t *testing.T) {
	const tag = "v9.1.1"
	const name = "SIA-9.1.1-Android-arm64-v8a.apk"
	digest := strings.Repeat("a", 64)
	info := githubCoreRelease{Tag: tag, Assets: []githubAsset{
		{Name: "SIA-9.1.1-OpenWrt-NanoPi-R28S-aarch64_generic.apk"},
		{Name: name, Digest: "sha256:" + digest, Size: 120,
			URL: "https://github.com/" + siaReleaseRepo + "/releases/download/" + tag + "/" + name},
	}}
	apk, err := selectSIARelease(info, "android")
	if err != nil || apk.asset.Name != name {
		t.Fatalf("incorrect Android update selected: %+v, %v", apk, err)
	}
	versions := androidReleaseVersions{
		Version: tag, APKSHA256: digest,
		Cores: map[string]string{"mihomo": "v1.19.35", "sing-box": "v1.14.9"},
	}
	raw, err := json.Marshal(versions)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	manifest := coreRelease{asset: githubAsset{Size: int64(len(raw)), Digest: "sha256:" + hex.EncodeToString(sum[:])}}
	parsed, err := readAndroidCoreVersions(strings.NewReader(string(raw)), apk, manifest)
	if err != nil || parsed["mihomo"] != "v1.19.35" || parsed["sing-box"] != "v1.14.9" {
		t.Fatalf("wrong Android core versions: %v, %v", parsed, err)
	}
	if _, err := readAndroidCoreVersions(strings.NewReader(string(raw)+" "), apk, manifest); err == nil {
		t.Fatal("accepted metadata with wrong size and digest")
	}
	apk.asset.Digest = "sha256:" + strings.Repeat("b", 64)
	if _, err := readAndroidCoreVersions(strings.NewReader(string(raw)), apk, manifest); err == nil {
		t.Fatal("accepted core versions tied to another APK")
	}
}

func TestAndroidDownloadedAPKBecomesAvailableOnlyAfterVerification(t *testing.T) {
	const payload = "release test fixture"
	sum := sha256.Sum256([]byte(payload))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()
	release := coreRelease{tag: "v9.1.1", asset: githubAsset{
		Name: "SIA-9.1.1-Android-arm64-v8a.apk", URL: server.URL,
		Size: int64(len(payload)), Digest: "sha256:" + hex.EncodeToString(sum[:]),
	}}
	s := &supervisor{files: engineFiles{platform: "android", state: t.TempDir()}}
	s.coreUpdates.release = map[string]coreRelease{siaUpdateItem: release, "mihomo": {tag: "v99.0.0"}}
	if view := s.viewCoreUpdatesLocked(); view.AndroidPackage != "" || !view.Application.CanUpdate || !view.Cores[0].CanUpdate {
		t.Fatalf("unexpected update state before download: %+v", view)
	}
	corrupt := release
	corrupt.asset.Digest = "sha256:" + strings.Repeat("0", 64)
	if err := s.prepareSIAUpdate(context.Background(), corrupt, false); err == nil ||
		cachedAndroidPackage(s.files.state, corrupt) != "" {
		t.Fatal("corrupt APK was offered for installation")
	}
	if err := s.prepareSIAUpdate(context.Background(), release, false); err != nil {
		t.Fatal(err)
	}
	view := s.viewCoreUpdatesLocked()
	if view.AndroidPackage == "" || view.Application.Notice == "" || view.Cores[0].Notice == "" {
		t.Fatalf("verified installation was not advertised: %+v", view)
	}
	raw, err := os.ReadFile(filepath.Join(softwareUpdateRoot(s.files.state), view.AndroidPackage))
	if err != nil || string(raw) != payload {
		t.Fatalf("cached APK did not match download: %q, %v", raw, err)
	}
}
