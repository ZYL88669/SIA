package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const androidAPKSuffix = "-Android-arm64-v8a"

var androidPackagePattern = regexp.MustCompile(`^SIA-([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})` + androidAPKSuffix + `-[a-f0-9]{64}\.apk$`)

type androidReleaseVersions struct {
	Version   string            `json:"version"`
	APKSHA256 string            `json:"apk_sha256"`
	Cores     map[string]string `json:"cores"`
}

func fetchAndroidCoreVersions(ctx context.Context, info githubCoreRelease, apk coreRelease, proxyAvailable bool) (map[string]string, error) {
	manifest, err := selectReleaseAsset(info, siaReleaseRepo, "SIA-"+info.Tag[1:]+"-Android-versions.json")
	if err != nil || manifest.asset.Size > 4096 {
		return nil, errors.New("此发布版缺少 Android 内核版本信息")
	}
	reply, err := githubRequest(ctx, http.MethodGet, manifest.asset.URL, proxyAvailable)
	if err != nil {
		return nil, err
	}
	defer reply.Body.Close()
	return readAndroidCoreVersions(reply.Body, apk, manifest)
}

func readAndroidCoreVersions(body io.Reader, apk, manifest coreRelease) (map[string]string, error) {
	raw, err := io.ReadAll(io.LimitReader(body, manifest.asset.Size+1))
	sum := sha256.Sum256(raw)
	if err != nil || int64(len(raw)) != manifest.asset.Size ||
		!strings.EqualFold("sha256:"+hex.EncodeToString(sum[:]), manifest.asset.Digest) {
		return nil, errors.New("Android 内核版本信息校验失败")
	}
	var versions androidReleaseVersions
	if json.Unmarshal(raw, &versions) != nil || versions.Version != apk.tag ||
		!strings.EqualFold("sha256:"+versions.APKSHA256, apk.asset.Digest) {
		return nil, errors.New("内核版本信息与 Android 安装包不符")
	}
	for _, engine := range coreEngines {
		if !stableCoreTag.MatchString(versions.Cores[engine]) {
			return nil, errors.New("Android 内核版本信息无效")
		}
	}
	return versions.Cores, nil
}

func androidPackageName(release coreRelease) string {
	if !newerCoreTag(release.tag, "v"+version) {
		return ""
	}
	digest, ok := strings.CutPrefix(release.asset.Digest, "sha256:")
	name := "SIA-" + release.tag[1:] + androidAPKSuffix + "-" + strings.ToLower(digest) + ".apk"
	if !ok || !androidPackagePattern.MatchString(name) {
		return ""
	}
	return name
}

func cachedAndroidPackage(state string, release coreRelease) string {
	name := androidPackageName(release)
	if name == "" {
		return ""
	}
	info, err := os.Lstat(filepath.Join(softwareUpdateRoot(state), name))
	if err != nil || !info.Mode().IsRegular() || info.Size() != release.asset.Size {
		return ""
	}
	return name
}

func pruneAndroidUpdateCache(state, keep string) {
	root := softwareUpdateRoot(state)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if parts := androidPackagePattern.FindStringSubmatch(name); parts != nil && name != keep &&
			(keep != "" || !newerCoreTag("v"+parts[1], "v"+version)) {
			_ = os.Remove(filepath.Join(root, name))
		}
		if suffix, ok := strings.CutPrefix(name, "update-"); entry.IsDir() && ok && suffix != "" &&
			strings.Trim(suffix, "0123456789") == "" {
			_ = os.RemoveAll(filepath.Join(root, name))
		}
	}
}
