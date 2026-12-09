package main

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const siaUpdateItem = "sia"
const siaReleaseRepo = "ZYL88669/SIA"

//go:embed openwrt_release.pem.pub
var openWrtReleaseKey []byte

//go:embed self_update_openwrt.sh
var openWrtUpdateScript []byte

func fetchSIARelease(ctx context.Context, platform, reference string, proxyAvailable bool) (coreRelease, error) {
	info, err := fetchSIAReleaseInfo(ctx, reference, proxyAvailable)
	if err != nil {
		return coreRelease{}, err
	}
	return selectSIARelease(info, platform)
}

func fetchSIAReleaseInfo(ctx context.Context, reference string, proxyAvailable bool) (githubCoreRelease, error) {
	info, err := fetchGitHubRelease(ctx, siaReleaseRepo, reference, proxyAvailable)
	if err != nil {
		return githubCoreRelease{}, err
	}
	if !stableCoreTag.MatchString(info.Tag) || (reference != "latest" && reference != "tags/"+info.Tag) {
		return githubCoreRelease{}, errors.New("SIA 发布版本无效")
	}
	return info, nil
}

func selectSIARelease(info githubCoreRelease, platform string) (coreRelease, error) {
	if !stableCoreTag.MatchString(info.Tag) {
		return coreRelease{}, errors.New("SIA 发布版本无效")
	}
	name := "SIA-" + info.Tag[1:]
	switch platform {
	case "windows":
		name += "-Windows-x64-Setup.exe"
	case "openwrt":
		name += "-OpenWrt-NanoPi-R28S-aarch64_generic.apk"
	case "android":
		name += androidAPKSuffix + ".apk"
	default:
		return coreRelease{}, errors.New("当前设备没有对应的 SIA 安装包")
	}
	return selectReleaseAsset(info, siaReleaseRepo, name)
}

func softwareUpdateRoot(state string) string {
	return filepath.Join(state, "software-updates")
}

func (s *supervisor) refreshSoftwareUpdateLocked() {
	if s.files.platform != "openwrt" {
		return
	}
	state := &s.coreUpdates
	if state.phase != "" && (state.phase != "applying" || state.engine != siaUpdateItem) {
		return
	}
	file := filepath.Join(softwareUpdateRoot(s.files.state), "result")
	info, err := os.Stat(file)
	if err != nil || info.Size() > 100 {
		return
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return
	}
	switch strings.TrimSpace(string(raw)) {
	case "RUNNING":
		if time.Since(info.ModTime()) < 4*time.Minute {
			state.phase, state.engine = "applying", siaUpdateItem
			return
		}
		state.softwareNotice = "升级流程未完成，请查看运行日志"
	case "UPDATED":
		state.softwareNotice = "SIA 已更新"
	case "ROLLED_BACK":
		state.softwareNotice = "升级失败，已恢复原版本"
	case "FAILED":
		state.softwareNotice = "升级校验未通过，或恢复需要检查"
	default:
		return
	}
	if state.engine == siaUpdateItem {
		state.phase, state.engine = "", ""
	}
}

func (s *supervisor) updateSIA(item string, release coreRelease, proxyAvailable bool) {
	state := &s.coreUpdates
	defer state.work.Done()
	ctx, cancel := context.WithTimeout(state.context, 5*time.Minute)
	defer cancel()
	err := s.prepareSIAUpdate(ctx, release, proxyAvailable)
	s.mu.Lock()
	defer s.mu.Unlock()
	state.phase, state.engine, state.failed = "", "", err != nil
	if err != nil {
		state.errors[item] = err.Error()
		s.note("SIA 更新失败 · " + safeFailureMessage(err))
		return
	}
	if s.files.platform == "android" {
		s.note("Android 更新包已下载")
		return
	}
	state.softwareNotice = "已打开安装程序"
	if s.files.platform == "openwrt" {
		state.phase, state.engine = "applying", siaUpdateItem
		state.softwareNotice = ""
	}
}

func (s *supervisor) prepareSIAUpdate(ctx context.Context, release coreRelease, proxyAvailable bool) error {
	root := softwareUpdateRoot(s.files.state)
	if s.files.platform == "android" && cachedAndroidPackage(s.files.state, release) != "" {
		return nil
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return errors.New("无法创建 SIA 更新目录，请检查存储空间")
	}
	dir, err := os.MkdirTemp(root, "update-")
	if err != nil {
		return errors.New("无法创建 SIA 更新目录，请检查存储空间")
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	packagePath := filepath.Join(dir, release.asset.Name)
	if err := downloadReleaseAsset(ctx, release, packagePath, proxyAvailable); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errors.New("SIA 更新已中断")
	}

	if s.files.platform == "android" {
		name := androidPackageName(release)
		if name == "" || os.Rename(packagePath, filepath.Join(root, name)) != nil {
			return errors.New("无法保存 Android 安装包")
		}
		pruneAndroidUpdateCache(s.files.state, name)
		return nil
	}
	if s.files.platform == "windows" {
		application, err := os.Executable()
		if err != nil {
			return errors.New("无法确认当前 SIA 安装位置")
		}
		installer := filepath.Join(root, release.asset.Name)
		if err := os.Rename(packagePath, installer); err != nil {
			return errors.New("无法保存 SIA 安装程序，请检查是否已打开")
		}
		cmd := exec.Command(installer)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "SIA_UPDATE_DIRECTORY="+filepath.Dir(application))
		if err := cmd.Start(); err != nil {
			return errors.New("无法打开 SIA 安装程序")
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}

	if s.files.state != "/etc/sia" {
		return errors.New("请从 OpenWrt 已安装的 SIA 服务更新")
	}
	rollback, err := fetchSIARelease(ctx, s.files.platform, "tags/v"+version, proxyAvailable)
	if err != nil {
		return errors.New("无法获取当前 SIA 版本的回滚安装包")
	}
	if err := downloadReleaseAsset(ctx, rollback, filepath.Join(dir, "previous.apk"), proxyAvailable); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(dir, "sia-release.pem.pub"), openWrtReleaseKey, 0600); err != nil {
		return errors.New("无法保存 SIA 签名公钥")
	}
	if err := atomicWrite(filepath.Join(dir, "apply.sh"), openWrtUpdateScript, 0700); err != nil {
		return errors.New("无法保存 SIA 升级程序")
	}
	log, err := os.OpenFile(filepath.Join(root, "last-update.log"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return errors.New("无法创建 SIA 升级记录")
	}
	defer log.Close()
	result := filepath.Join(root, "result")
	if ctx.Err() != nil {
		return errors.New("SIA 更新已中断")
	}
	if err := atomicWrite(result, []byte("RUNNING\n"), 0600); err != nil {
		return errors.New("无法保存 SIA 升级状态")
	}
	cmd := exec.Command("/bin/sh", filepath.Join(dir, "apply.sh"), dir, packagePath, version, release.tag[1:], result)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	if err := startDetachedUpdate(cmd); err != nil {
		_ = atomicWrite(result, []byte("FAILED\n"), 0600)
		return errors.New("无法启动 OpenWrt 升级")
	}
	keep = true
	return nil
}
