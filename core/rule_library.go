package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const ruleLibraryItem = "geo"
const ruleLibraryRepo = "MetaCubeX/meta-rules-dat"
const maxRuleLibraryFile = 16 << 20

var ruleLibraryBranches = [...]string{"meta", "sing"}
var ruleLibraryAssets = [...]struct {
	name, path string
}{
	{"cn-domains.mrs", "geo/geosite/cn.mrs"},
	{"cn-ips.mrs", "geo/geoip/cn.mrs"},
	{"cn-domains.srs", "geo/geosite/cn.srs"},
	{"cn-ips.srs", "geo/geoip/cn.srs"},
}

//go:embed bundled_rule_library.json
var bundledRuleLibrary []byte

var libraryCommit = regexp.MustCompile(`^[a-f0-9]{40}$`)
var libraryDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var libraryFolder = regexp.MustCompile(`^edition-[0-9]{1,20}$`)

type libraryRevision struct {
	Commit  string    `json:"commit"`
	Updated time.Time `json:"updated"`
}

type libraryAsset struct {
	ETag   string `json:"etag"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
}

type libraryRelease struct {
	Revisions [len(ruleLibraryBranches)]libraryRevision `json:"revisions"`
	Files     [len(ruleLibraryAssets)]libraryAsset      `json:"files"`
}

type libraryInstall struct {
	Folder  string         `json:"folder"`
	Release libraryRelease `json:"release"`
}

func (release libraryRelease) valid() bool {
	for _, rev := range release.Revisions {
		if !libraryCommit.MatchString(rev.Commit) || rev.Updated.IsZero() {
			return false
		}
	}
	for _, file := range release.Files {
		if !libraryDigest.MatchString(file.ETag) || file.Size <= 0 || file.Size > maxRuleLibraryFile {
			return false
		}
	}
	return true
}

func (release libraryRelease) versionLabel() string {
	if !release.valid() {
		return ""
	}
	stamp := release.Revisions[0].Updated
	for _, revision := range release.Revisions[1:] {
		if revision.Updated.After(stamp) {
			stamp = revision.Updated
		}
	}
	return stamp.UTC().Format(time.RFC3339)
}

func (release libraryRelease) sameFiles(other libraryRelease) bool {
	for index, file := range release.Files {
		if file.ETag != other.Files[index].ETag || file.Size != other.Files[index].Size {
			return false
		}
	}
	return true
}

func (release libraryRelease) newerThan(current libraryRelease) bool {
	if !release.valid() || release.sameFiles(current) {
		return false
	}
	for index, revision := range release.Revisions {
		if revision.Updated.Before(current.Revisions[index].Updated) {
			return false
		}
	}
	return true
}

func (release *libraryRelease) fileURL(index int) string {
	return "https://raw.githubusercontent.com/" + ruleLibraryRepo + "/" +
		release.Revisions[index/2].Commit + "/" + ruleLibraryAssets[index].path
}

func (release libraryRelease) matchesDirectory(dir string) bool {
	if !release.valid() {
		return false
	}
	for index, file := range release.Files {
		if !libraryDigest.MatchString(file.SHA256) {
			return false
		}
		path := filepath.Join(dir, ruleLibraryAssets[index].name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != file.SHA256 {
			return false
		}
	}
	return true
}

func ruleLibraryRoot(state string) string {
	return filepath.Join(state, "rule-library")
}

func (s *supervisor) loadRuleLibrary() {
	var bundled libraryRelease
	if json.Unmarshal(bundledRuleLibrary, &bundled) == nil && bundled.matchesDirectory(s.files.geoDir) {
		s.coreUpdates.rulesInstalled = libraryInstall{Release: bundled}
	}
	root := ruleLibraryRoot(s.files.state)
	marker, err := os.Open(filepath.Join(root, "active.json"))
	if err != nil {
		return
	}
	defer marker.Close()
	var active libraryInstall
	if json.NewDecoder(io.LimitReader(marker, 8192)).Decode(&active) != nil || !libraryFolder.MatchString(active.Folder) {
		return
	}
	dir := filepath.Join(root, active.Folder)
	if !active.Release.matchesDirectory(dir) || s.coreUpdates.rulesInstalled.Release.newerThan(active.Release) {
		return
	}
	s.files.geoDir = dir
	s.coreUpdates.rulesInstalled = active
}

type libraryRequest func(ctx context.Context, method, address string) (*http.Response, error)

func readLibraryRevision(ctx context.Context, branch string, request libraryRequest) (libraryRevision, error) {
	reply, err := request(ctx, http.MethodGet, "https://github.com/"+ruleLibraryRepo+"/commits/"+branch+".atom")
	if err != nil {
		return libraryRevision{}, err
	}
	defer reply.Body.Close()
	var feed struct {
		Entries []struct {
			ID      string    `xml:"id"`
			Updated time.Time `xml:"updated"`
		} `xml:"entry"`
	}
	if xml.NewDecoder(io.LimitReader(reply.Body, 512<<10)).Decode(&feed) != nil || len(feed.Entries) == 0 {
		return libraryRevision{}, errors.New("无法读取规则库版本")
	}
	const prefix = "tag:github.com,2008:Grit::Commit/"
	commit, ok := strings.CutPrefix(feed.Entries[0].ID, prefix)
	if !ok || !libraryCommit.MatchString(commit) || feed.Entries[0].Updated.IsZero() {
		return libraryRevision{}, errors.New("规则库版本信息无效")
	}
	return libraryRevision{Commit: commit, Updated: feed.Entries[0].Updated}, nil
}

func readLibraryAsset(ctx context.Context, address string, request libraryRequest) (libraryAsset, error) {
	reply, err := request(ctx, http.MethodHead, address)
	if err != nil {
		return libraryAsset{}, err
	}
	defer reply.Body.Close()
	tag := strings.Trim(reply.Header.Get("ETag"), `"`)
	if !libraryDigest.MatchString(tag) || reply.ContentLength <= 0 || reply.ContentLength > maxRuleLibraryFile {
		return libraryAsset{}, errors.New("规则库文件版本信息无效")
	}
	return libraryAsset{ETag: tag, Size: reply.ContentLength}, nil
}

func fetchRuleLibrary(ctx context.Context, request libraryRequest) (libraryRelease, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var release libraryRelease
	results := make(chan error, len(ruleLibraryBranches))
	for index, branch := range ruleLibraryBranches {
		go func() {
			revision, err := readLibraryRevision(ctx, branch, request)
			if err == nil {
				release.Revisions[index] = revision
				for assetIndex := index * 2; assetIndex < (index+1)*2; assetIndex++ {
					release.Files[assetIndex], err = readLibraryAsset(ctx, release.fileURL(assetIndex), request)
					if err != nil {
						break
					}
				}
			}
			results <- err
		}()
	}
	var firstError error
	for range ruleLibraryBranches {
		if err := <-results; err != nil && firstError == nil {
			firstError = err
			cancel()
		}
	}
	return release, firstError
}

func downloadLibraryAsset(ctx context.Context, address, destination string, asset libraryAsset, request libraryRequest) (string, error) {
	reply, err := request(ctx, http.MethodGet, address)
	if err != nil {
		return "", err
	}
	defer reply.Body.Close()
	if strings.Trim(reply.Header.Get("ETag"), `"`) != asset.ETag ||
		(reply.ContentLength >= 0 && reply.ContentLength != asset.Size) {
		return "", errors.New("规则库版本已变化，请重新打开更新管理")
	}
	data, err := io.ReadAll(io.LimitReader(reply.Body, asset.Size+1))
	if err != nil || int64(len(data)) != asset.Size {
		return "", errors.New("规则库下载未完成")
	}
	format := []byte{0x28, 0xb5, 0x2f, 0xfd}
	if filepath.Ext(destination) == ".srs" {
		format = []byte("SRS")
	}
	if !bytes.HasPrefix(data, format) {
		return "", errors.New("规则库文件格式无效")
	}
	if err := atomicWrite(destination, data, 0600); err != nil {
		return "", errors.New("无法保存规则库，请检查存储空间")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (s *supervisor) updateRuleLibrary(release libraryRelease, proxyAvailable bool) {
	state := &s.coreUpdates
	defer state.work.Done()
	ctx, cancel := context.WithTimeout(state.context, 2*time.Minute)
	defer cancel()
	err := s.prepareRuleLibrary(ctx, release, proxyAvailable)
	s.mu.Lock()
	defer s.mu.Unlock()
	state.phase, state.engine, state.failed = "", "", err != nil
	state.message = ""
	if err != nil {
		state.errors[ruleLibraryItem] = err.Error()
		s.note("规则库更新失败 · " + safeFailureMessage(err))
		return
	}
	delete(state.errors, ruleLibraryItem)
	s.note("规则库已更新")
}

func (s *supervisor) prepareRuleLibrary(ctx context.Context, release libraryRelease, proxyAvailable bool) error {
	root := ruleLibraryRoot(s.files.state)
	if err := os.MkdirAll(root, 0700); err != nil {
		return errors.New("无法创建规则库目录，请检查存储空间")
	}
	dir, err := os.MkdirTemp(root, "edition-")
	if err != nil {
		return errors.New("无法创建规则库目录，请检查存储空间")
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	request := func(ctx context.Context, method, address string) (*http.Response, error) {
		return githubRequest(ctx, method, address, proxyAvailable)
	}
	for index, asset := range ruleLibraryAssets {
		hash, err := downloadLibraryAsset(ctx, release.fileURL(index), filepath.Join(dir, asset.name), release.Files[index], request)
		if err != nil {
			return err
		}
		release.Files[index].SHA256 = hash
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return errors.New("规则库更新已中断")
	}
	s.coreUpdates.phase = "applying"
	install := libraryInstall{Folder: filepath.Base(dir), Release: release}
	if err := s.activateRuleLibraryLocked(ctx, install); err != nil {
		return err
	}
	keep = true
	return nil
}

func (s *supervisor) activateRuleLibraryLocked(ctx context.Context, install libraryInstall) error {
	root := ruleLibraryRoot(s.files.state)
	dir := filepath.Join(root, install.Folder)
	if !libraryFolder.MatchString(install.Folder) || !install.Release.matchesDirectory(dir) {
		return errors.New("规则库文件校验失败")
	}

	files := s.files
	files.geoDir = dir
	for _, engine := range coreEngines {
		probe := defaultProfile()
		probe.Engine = engine
		path := filepath.Join(dir, "check-"+engine+".conf")
		err := s.checkEngineConfig(ctx, files, probe, path)
		_ = os.Remove(path)
		if err != nil {
			return errors.New("新规则库无法加载，已保留原规则库")
		}
	}
	if ctx.Err() != nil {
		return errors.New("规则库更新已中断")
	}

	previousDir, previous := s.files.geoDir, s.coreUpdates.rulesInstalled
	restart := s.runningLocked() && s.profile.Mode == "rule"
	s.files.geoDir = dir
	var err error
	if restart {
		if err = s.stop(); err == nil {
			err = s.start()
		}
	}
	if err == nil {
		marker, _ := json.Marshal(install)
		err = atomicWrite(filepath.Join(root, "active.json"), marker, 0600)
	}
	if err != nil {
		if restart && s.runningLocked() {
			_ = s.stop()
		}
		s.files.geoDir = previousDir
		if restart && s.start() != nil {
			return errors.New("已恢复原规则库。请查看运行日志并启动代理")
		}
		return errors.New("新规则库未生效，已恢复原规则库")
	}

	s.coreUpdates.rulesInstalled = install
	if libraryFolder.MatchString(previous.Folder) && previous.Folder != install.Folder {
		_ = os.RemoveAll(filepath.Join(root, previous.Folder))
	}
	return nil
}
