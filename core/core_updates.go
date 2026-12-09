package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var coreEngines = [...]string{"mihomo", "sing-box"}
var coreVersionOutput = regexp.MustCompile(`(?im)^(?:mihomo(?: meta)?|sing-box version) v?([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})(?:\s|$)`)

type coreInstall struct {
	Tag    string `json:"tag"`
	Folder string `json:"folder"`
}

func (install coreInstall) valid() bool {
	suffix, ok := strings.CutPrefix(install.Folder, install.Tag+"-")
	return stableCoreTag.MatchString(install.Tag) && ok && suffix != "" &&
		len(suffix) <= 20 && strings.Trim(suffix, "0123456789") == ""
}

type coreUpdateState struct {
	context        context.Context
	work           sync.WaitGroup
	phase          string
	engine         string
	message        string
	failed         bool
	release        map[string]coreRelease
	current        map[string]string
	errors         map[string]string
	rulesInstalled libraryInstall
	rulesLatest    libraryRelease
	softwareNotice string
}

type coreVersionView struct {
	Engine    string `json:"engine"`
	Installed string `json:"installed"`
	Latest    string `json:"latest"`
	CanUpdate bool   `json:"can_update"`
	Error     string `json:"error,omitempty"`
	Notice    string `json:"notice,omitempty"`
}

type coreUpdatesView struct {
	Cores          []coreVersionView `json:"cores"`
	RuleLibrary    coreVersionView   `json:"rule_library"`
	Application    coreVersionView   `json:"application"`
	AndroidPackage string            `json:"android_package,omitempty"`
	Phase          string            `json:"phase,omitempty"`
	Engine         string            `json:"engine,omitempty"`
	Message        string            `json:"message,omitempty"`
	Failed         bool              `json:"failed,omitempty"`
}

func bundledCoreVersion(engine string) string {
	if engine == "mihomo" {
		return "v1.19.34"
	}
	return "v1.14.8"
}

func coreUpdatesSupported(platform string) bool {
	return (platform == "windows" && runtime.GOOS == "windows" && runtime.GOARCH == "amd64") ||
		(platform == "openwrt" && runtime.GOOS == "linux" && runtime.GOARCH == "arm64") ||
		(platform == "android" && runtime.GOOS == "android" && runtime.GOARCH == "arm64")
}

func coreInstallRoot(state, engine string) string {
	return filepath.Join(state, "core-updates", engine)
}

func (f *engineFiles) loadCoreInstalls() {
	f.coreInstalls = make(map[string]coreInstall)
	for _, engine := range coreEngines {
		root := coreInstallRoot(f.state, engine)
		marker, err := os.Open(filepath.Join(root, "active.json"))
		if err != nil {
			continue
		}
		var install coreInstall
		err = json.NewDecoder(io.LimitReader(marker, 1024)).Decode(&install)
		marker.Close()
		if err != nil || !install.valid() || newerCoreTag(bundledCoreVersion(engine), install.Tag) {
			continue
		}
		dir := filepath.Join(root, install.Folder)
		info, err := os.Stat(filepath.Join(dir, f.executableName(engine)))
		if err == nil && info.Mode().IsRegular() {
			f.coreInstalls[engine] = install
		}
	}
}

func (s *supervisor) viewCoreUpdatesLocked() coreUpdatesView {
	s.refreshSoftwareUpdateLocked()
	state := &s.coreUpdates
	view := coreUpdatesView{Phase: state.phase, Engine: state.engine, Message: state.message, Failed: state.failed}
	android := s.files.platform == "android"
	if android {
		view.AndroidPackage = cachedAndroidPackage(s.files.state, state.release[siaUpdateItem])
	}
	for _, engine := range coreEngines {
		installed, checked := state.current[engine]
		if !checked {
			installed = bundledCoreVersion(engine)
			if active := s.files.coreInstalls[engine]; active.valid() {
				installed = active.Tag
			}
		}
		latest := state.release[engine].tag
		item := coreVersionView{
			Engine: engine, Installed: installed, Latest: latest, Error: state.errors[engine],
			CanUpdate: latest != "" && (installed == "" || newerCoreTag(latest, installed)),
		}
		if android {
			item.Notice = "随新版 SIA 安装包更新"
			if item.CanUpdate && view.AndroidPackage != "" {
				item.Notice = "下载完成，可打开 Android 安装"
			}
		}
		view.Cores = append(view.Cores, item)
	}
	rules := state.rulesInstalled.Release
	installed, latest := rules.versionLabel(), state.rulesLatest.versionLabel()
	if latest != "" && state.rulesLatest.sameFiles(rules) {
		installed = latest
	}
	view.RuleLibrary = coreVersionView{
		Engine: ruleLibraryItem, Installed: installed, Latest: latest,
		CanUpdate: state.rulesLatest.newerThan(rules), Error: state.errors[ruleLibraryItem],
	}
	siaLatest := state.release[siaUpdateItem].tag
	view.Application = coreVersionView{
		Engine: siaUpdateItem, Installed: "v" + version, Latest: siaLatest,
		CanUpdate: newerCoreTag(siaLatest, "v"+version), Error: state.errors[siaUpdateItem],
		Notice: state.softwareNotice,
	}
	if view.AndroidPackage != "" {
		view.Application.Notice = "下载完成，可打开 Android 安装"
	}
	return view
}

func (s *supervisor) startCoreOperationLocked(action, engine string) error {
	s.refreshSoftwareUpdateLocked()
	state := &s.coreUpdates
	if !coreUpdatesSupported(s.files.platform) || state.context == nil || state.context.Err() != nil {
		return errors.New("当前设备无法使用更新管理")
	}
	if state.phase != "" {
		return errors.New("已有更新操作正在进行")
	}
	proxyAvailable := s.runningLocked() && s.coreReady && s.profile.Mode != "direct"
	if action == "core-check" {
		state.phase, state.engine, state.message, state.failed = "checking", "", "", false
		paths := make(map[string]string, len(coreEngines))
		for _, core := range coreEngines {
			paths[core] = s.files.executable(core)
		}
		state.work.Add(1)
		go s.checkCoreReleases(paths, proxyAvailable)
		return nil
	}
	if engine == ruleLibraryItem {
		if !state.rulesLatest.newerThan(state.rulesInstalled.Release) {
			return errors.New("请重新打开更新管理检查规则库版本")
		}
		state.phase, state.engine, state.message, state.failed = "downloading", ruleLibraryItem, "", false
		delete(state.errors, ruleLibraryItem)
		state.work.Add(1)
		go s.updateRuleLibrary(state.rulesLatest, proxyAvailable)
		return nil
	}
	if engine == siaUpdateItem || s.files.platform == "android" {
		if engine != siaUpdateItem && (coreRepository(engine) == "" ||
			!newerCoreTag(state.release[engine].tag, state.current[engine])) {
			return errors.New("当前 Android 发布版没有此核心的更新")
		}
		release := state.release[siaUpdateItem]
		if !newerCoreTag(release.tag, "v"+version) {
			return errors.New("请重新打开更新管理检查 SIA 版本")
		}
		state.phase, state.engine, state.message, state.failed = "downloading", engine, "", false
		state.softwareNotice = ""
		delete(state.errors, engine)
		state.work.Add(1)
		go s.updateSIA(engine, release, proxyAvailable)
		return nil
	}
	if coreRepository(engine) == "" {
		return errors.New("请选择要更新的代理核心")
	}
	release, checked := state.release[engine]
	if !checked {
		return errors.New("请重新打开更新管理检查版本")
	}
	current := state.current[engine]
	if current != "" && !newerCoreTag(release.tag, current) {
		return errors.New("当前核心已是最新版本")
	}
	state.phase, state.engine, state.message, state.failed = "downloading", engine, "", false
	delete(state.errors, engine)
	state.work.Add(1)
	go s.updateCore(engine, release, proxyAvailable)
	return nil
}

func installedCoreVersion(ctx context.Context, executable, engine string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	arg := "version"
	if engine == "mihomo" {
		arg = "-v"
	}
	cmd := exec.CommandContext(ctx, executable, arg)
	cmd.Dir = filepath.Dir(executable)
	setupProcess(cmd)
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	match := coreVersionOutput.FindSubmatch(output)
	if len(match) == 2 {
		return "v" + string(match[1])
	}
	return ""
}

func (s *supervisor) checkCoreReleases(paths map[string]string, proxyAvailable bool) {
	state := &s.coreUpdates
	defer state.work.Done()
	ctx, cancel := context.WithTimeout(state.context, 50*time.Second)
	defer cancel()
	type checkResult struct {
		item, installed string
		release         coreRelease
		rules           libraryRelease
		err             error
		androidCores    map[string]string
		androidError    error
	}
	count := len(coreEngines) + 2
	results := make(chan checkResult, count)
	platform := s.files.platform
	for _, engine := range coreEngines {
		go func() {
			installed := installedCoreVersion(ctx, paths[engine], engine)
			if platform == "android" {
				if installed == "" {
					installed = bundledCoreVersion(engine)
				}
				results <- checkResult{item: engine, installed: installed}
				return
			}
			release, err := fetchCoreRelease(ctx, engine, platform, runtime.GOARCH, proxyAvailable)
			results <- checkResult{item: engine, installed: installed, release: release, err: err}
		}()
	}
	go func() {
		request := func(ctx context.Context, method, address string) (*http.Response, error) {
			return githubRequest(ctx, method, address, proxyAvailable)
		}
		rules, err := fetchRuleLibrary(ctx, request)
		results <- checkResult{item: ruleLibraryItem, rules: rules, err: err}
	}()
	go func() {
		result := checkResult{item: siaUpdateItem, installed: "v" + version}
		info, err := fetchSIAReleaseInfo(ctx, "latest", proxyAvailable)
		if err == nil {
			result.release, err = selectSIARelease(info, platform)
		}
		result.err = err
		if platform == "android" && err == nil && newerCoreTag(info.Tag, result.installed) {
			result.androidCores, result.androidError = fetchAndroidCoreVersions(ctx, info, result.release, proxyAvailable)
		}
		results <- result
	}()

	current := make(map[string]string, count)
	releases := make(map[string]coreRelease, count)
	failures := make(map[string]string)
	var rules libraryRelease
	var androidCheck checkResult
	for range count {
		result := <-results
		current[result.item] = result.installed
		if result.err != nil {
			failures[result.item] = result.err.Error()
		} else if result.item == ruleLibraryItem {
			rules = result.rules
		} else {
			releases[result.item] = result.release
		}
		if platform == "android" && result.item == siaUpdateItem {
			androidCheck = result
		}
	}
	if platform == "android" {
		for _, engine := range coreEngines {
			switch {
			case androidCheck.err != nil:
				failures[engine] = androidCheck.err.Error()
			case androidCheck.androidError != nil:
				failures[engine] = androidCheck.androidError.Error()
			case androidCheck.androidCores != nil:
				releases[engine] = coreRelease{tag: androidCheck.androidCores[engine]}
			default:
				releases[engine] = coreRelease{tag: current[engine]}
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state.current, state.release, state.errors = current, releases, failures
	state.rulesLatest = rules
	state.phase, state.message, state.failed = "", "", len(failures) != 0
}

func (s *supervisor) updateCore(engine string, release coreRelease, proxyAvailable bool) {
	state := &s.coreUpdates
	defer state.work.Done()
	ctx, cancel := context.WithTimeout(state.context, 4*time.Minute)
	defer cancel()
	err := s.prepareCoreUpdate(ctx, engine, release, proxyAvailable)
	s.mu.Lock()
	defer s.mu.Unlock()
	state.phase, state.engine, state.failed = "", "", err != nil
	if err != nil {
		state.errors[engine] = err.Error()
		state.message = ""
		s.note("核心更新失败 · " + engine + " · " + safeFailureMessage(err))
		return
	}
	state.current[engine] = release.tag
	state.message = engine + " 已更新至 " + release.tag
	s.note(state.message)
}

func (s *supervisor) prepareCoreUpdate(ctx context.Context, engine string, release coreRelease, proxyAvailable bool) error {
	root := coreInstallRoot(s.files.state, engine)
	if err := os.MkdirAll(root, 0700); err != nil {
		return errors.New("无法创建核心更新目录，请检查存储空间")
	}
	dir, err := os.MkdirTemp(root, release.tag+"-")
	if err != nil {
		return errors.New("无法创建核心更新目录，请检查存储空间")
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	archive := filepath.Join(dir, "download")
	if err := downloadReleaseAsset(ctx, release, archive, proxyAvailable); err != nil {
		return err
	}
	if err := unpackCoreArchive(archive, dir, engine, s.files.platform); err != nil {
		return errors.New("无法解压核心安装包，请检查存储空间")
	}
	_ = os.Remove(archive)
	if installedCoreVersion(ctx, filepath.Join(dir, s.files.executableName(engine)), engine) != release.tag {
		return errors.New("下载的核心无法运行或版本不匹配")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return errors.New("核心更新已中断")
	}
	s.coreUpdates.phase = "applying"
	install := coreInstall{Tag: release.tag, Folder: filepath.Base(dir)}
	if err := s.activateCoreUpdateLocked(engine, install); err != nil {
		return err
	}
	keep = true
	return nil
}

func (s *supervisor) activateCoreUpdateLocked(engine string, install coreInstall) error {
	previous := s.files.coreInstalls[engine]
	active := s.profile.Engine == engine && s.runningLocked()
	if s.files.coreInstalls == nil {
		s.files.coreInstalls = make(map[string]coreInstall)
	}
	s.files.coreInstalls[engine] = install
	restore := func() {
		if previous.valid() {
			s.files.coreInstalls[engine] = previous
		} else {
			delete(s.files.coreInstalls, engine)
		}
	}
	profile := s.profile
	profile.Engine = engine
	config, err := s.check(profile)
	if err != nil {
		restore()
		return errors.New("新核心无法加载当前配置，已保留原核心")
	}
	if active {
		if err = s.stop(); err == nil {
			err = s.startChecked(profile, config)
		}
	}
	if err == nil {
		raw, _ := json.Marshal(install)
		err = atomicWrite(filepath.Join(coreInstallRoot(s.files.state, engine), "active.json"), raw, 0600)
	}
	if err != nil {
		if active && s.runningLocked() {
			_ = s.stop()
		}
		restore()
		if active && s.start() != nil {
			return errors.New("新核心未生效，已恢复原核心文件。请检查运行日志并启动代理")
		}
		return errors.New("新核心未生效，已恢复原核心")
	}
	if previous.valid() && previous.Folder != install.Folder {
		_ = os.RemoveAll(filepath.Join(coreInstallRoot(s.files.state, engine), previous.Folder))
	}
	return nil
}
