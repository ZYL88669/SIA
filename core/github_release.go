package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxCoreDownload = 128 << 20
const maxCoreFiles = 160 << 20

var stableCoreTag = regexp.MustCompile(`^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)

type githubAsset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	URL    string `json:"browser_download_url"`
}

type githubCoreRelease struct {
	Tag        string        `json:"tag_name"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Assets     []githubAsset `json:"assets"`
}

type coreRelease struct {
	tag   string
	asset githubAsset
}

func coreRepository(engine string) string {
	switch engine {
	case "mihomo":
		return "MetaCubeX/mihomo"
	case "sing-box":
		return "SagerNet/sing-box"
	default:
		return ""
	}
}

func coreAssetName(engine, platform, architecture, tag string) string {
	if !stableCoreTag.MatchString(tag) {
		return ""
	}
	switch {
	case engine == "mihomo" && platform == "windows" && architecture == "amd64":
		return "mihomo-windows-amd64-v1-" + tag + ".zip"
	case engine == "mihomo" && platform == "openwrt" && architecture == "arm64":
		return "mihomo-linux-arm64-" + tag + ".gz"
	case engine == "sing-box" && platform == "windows" && architecture == "amd64":
		return "sing-box-" + tag[1:] + "-windows-amd64.zip"
	case engine == "sing-box" && platform == "openwrt" && architecture == "arm64":
		return "sing-box-" + tag[1:] + "-linux-arm64-musl.tar.gz"
	}
	return ""
}

func selectCoreRelease(release githubCoreRelease, engine, platform, architecture string) (coreRelease, error) {
	return selectReleaseAsset(release, coreRepository(engine), coreAssetName(engine, platform, architecture, release.Tag))
}

func selectReleaseAsset(release githubCoreRelease, repository, name string) (coreRelease, error) {
	if release.Draft || release.Prerelease || name == "" || !stableCoreTag.MatchString(release.Tag) {
		return coreRelease{}, errors.New("GitHub 没有当前设备可用的稳定版本")
	}
	expectedURL := "https://github.com/" + repository + "/releases/download/" + release.Tag + "/" + name
	for _, asset := range release.Assets {
		if asset.Name != name {
			continue
		}
		hash, ok := strings.CutPrefix(asset.Digest, "sha256:")
		bytes, err := hex.DecodeString(hash)
		if asset.URL != expectedURL || asset.Size <= 0 || asset.Size > maxCoreDownload ||
			!ok || err != nil || len(bytes) != sha256.Size {
			return coreRelease{}, errors.New("GitHub 发布文件缺少有效的下载或校验信息")
		}
		return coreRelease{tag: release.Tag, asset: asset}, nil
	}
	return coreRelease{}, errors.New("GitHub 发布缺少当前设备的安装包")
}

func githubRequest(ctx context.Context, method, address string, proxyAvailable bool) (*http.Response, error) {
	proxy := &url.URL{Scheme: "http", Host: listenAddress(proxyPort)}
	var rateLimit error
	for _, useProxy := range []bool{false, true} {
		if useProxy && !proxyAvailable {
			break
		}
		request, err := http.NewRequestWithContext(ctx, method, address, nil)
		if err != nil {
			return nil, errors.New("GitHub 请求地址无效")
		}
		request.Header.Set("User-Agent", "SIA/"+version)
		if request.URL.Hostname() == "api.github.com" {
			request.Header.Set("Accept", "application/vnd.github+json")
		}
		if request.URL.Hostname() == "raw.githubusercontent.com" {
			request.Header.Set("Accept-Encoding", "identity")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = (&net.Dialer{Timeout: 8 * time.Second}).DialContext
		transport.ResponseHeaderTimeout = 10 * time.Second
		transport.DisableKeepAlives = true
		if useProxy {
			transport.Proxy = http.ProxyURL(proxy)
		}
		client := &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 3 || req.URL.Scheme != "https" || req.URL.Port() != "" || req.URL.User != nil {
					return http.ErrUseLastResponse
				}
				switch req.URL.Hostname() {
				case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "raw.githubusercontent.com":
					return nil
				}
				return http.ErrUseLastResponse
			},
		}
		reply, err := client.Do(request)
		if err == nil {
			if reply.StatusCode == http.StatusOK {
				return reply, nil
			}
			reply.Body.Close()
			if reply.StatusCode == http.StatusForbidden || reply.StatusCode == http.StatusTooManyRequests {
				rateLimit = errors.New("GitHub 暂时限制访问，请稍后再试")
				continue
			}
			return nil, fmt.Errorf("GitHub 返回 HTTP %d", reply.StatusCode)
		}
		if ctx.Err() != nil {
			break
		}
	}
	if rateLimit != nil {
		return nil, rateLimit
	}
	return nil, errors.New("无法连接 GitHub，请检查网络后重试")
}

func fetchCoreRelease(ctx context.Context, engine, platform, architecture string, proxyAvailable bool) (coreRelease, error) {
	info, err := fetchGitHubRelease(ctx, coreRepository(engine), "latest", proxyAvailable)
	if err != nil {
		return coreRelease{}, err
	}
	return selectCoreRelease(info, engine, platform, architecture)
}

func fetchGitHubRelease(ctx context.Context, repository, reference string, proxyAvailable bool) (githubCoreRelease, error) {
	reply, err := githubRequest(ctx, http.MethodGet, "https://api.github.com/repos/"+repository+"/releases/"+reference, proxyAvailable)
	if err != nil {
		return githubCoreRelease{}, err
	}
	defer reply.Body.Close()
	var info githubCoreRelease
	if err := json.NewDecoder(io.LimitReader(reply.Body, 4<<20)).Decode(&info); err != nil {
		return githubCoreRelease{}, errors.New("无法读取 GitHub 发布信息")
	}
	return info, nil
}

func downloadReleaseAsset(ctx context.Context, release coreRelease, destination string, proxyAvailable bool) error {
	reply, err := githubRequest(ctx, http.MethodGet, release.asset.URL, proxyAvailable)
	if err != nil {
		return err
	}
	defer reply.Body.Close()
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("无法保存安装包，请检查存储空间")
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(reply.Body, release.asset.Size+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || written != release.asset.Size {
		return errors.New("安装包下载未完成，请检查网络和存储空间")
	}
	if !strings.EqualFold("sha256:"+hex.EncodeToString(hash.Sum(nil)), release.asset.Digest) {
		return errors.New("安装包 SHA-256 校验失败")
	}
	return nil
}

func newerCoreTag(latest, installed string) bool {
	if !stableCoreTag.MatchString(latest) || !stableCoreTag.MatchString(installed) {
		return false
	}
	left, right := strings.Split(latest[1:], "."), strings.Split(installed[1:], ".")
	for index := range left {
		a, _ := strconv.Atoi(left[index])
		b, _ := strconv.Atoi(right[index])
		if a != b {
			return a > b
		}
	}
	return false
}

func unpackCoreArchive(archive, directory, engine, platform string) error {
	if platform == "windows" {
		return unpackWindowsCore(archive, directory, engine)
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	stream, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer stream.Close()
	if engine == "mihomo" {
		return writeCoreFile(directory, engine, stream, maxCoreFiles)
	}
	tarball := tar.NewReader(io.LimitReader(stream, maxCoreFiles+1))
	for {
		header, err := tarball.Next()
		if err != nil {
			return err
		}
		if path.Base(header.Name) == engine && header.Typeflag == tar.TypeReg && header.Size > 0 {
			return writeCoreFile(directory, engine, tarball, maxCoreFiles)
		}
	}
}

func unpackWindowsCore(archive, directory, engine string) error {
	source, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer source.Close()
	wanted := map[string]string{"sing-box.exe": "sing-box.exe", "libcronet.dll": "libcronet.dll"}
	if engine == "mihomo" {
		wanted = map[string]string{"mihomo-windows-amd64-v1.exe": "mihomo.exe"}
	}
	var total uint64
	for _, entry := range source.File {
		name := path.Base(entry.Name)
		target, ok := wanted[name]
		if !ok || !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 {
			continue
		}
		if entry.UncompressedSize64 > maxCoreFiles-total {
			return errors.New("核心解压后的文件超出大小限制")
		}
		input, err := entry.Open()
		if err != nil {
			return err
		}
		err = writeCoreFile(directory, target, input, int64(entry.UncompressedSize64))
		input.Close()
		if err != nil {
			return err
		}
		total += entry.UncompressedSize64
		delete(wanted, name)
	}
	if len(wanted) != 0 {
		return errors.New("核心安装包文件不完整")
	}
	return nil
}

func writeCoreFile(directory, name string, source io.Reader, maxBytes int64) error {
	file, err := os.OpenFile(filepath.Join(directory, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(file, io.LimitReader(source, maxBytes+1))
	syncErr := file.Sync()
	closeErr := file.Close()
	if written == 0 || written > maxBytes {
		return errors.New("核心文件大小无效")
	}
	return errors.Join(copyErr, syncErr, closeErr)
}
