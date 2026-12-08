//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const internetSettings = "Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings"
const ownProxy = "127.0.0.1:17689"

type proxySnapshot struct {
	Enable   *uint32 `json:"enable"`
	Server   *string `json:"server"`
	Override *string `json:"override"`
	PAC      *string `json:"pac"`
}

func readString(k registry.Key, name string) (*string, error) {
	v, _, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return nil, nil
	}
	return &v, err
}

func readProxy(k registry.Key) (proxySnapshot, error) {
	var before proxySnapshot
	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err == nil {
		v := uint32(enabled)
		before.Enable = &v
	} else if !errors.Is(err, registry.ErrNotExist) {
		return before, err
	}
	if before.Server, err = readString(k, "ProxyServer"); err != nil {
		return before, err
	}
	if before.Override, err = readString(k, "ProxyOverride"); err != nil {
		return before, err
	}
	before.PAC, err = readString(k, "AutoConfigURL")
	return before, err
}

func deleteValue(k registry.Key, name string) error {
	if err := k.DeleteValue(name); !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func writeString(k registry.Key, name string, value *string) error {
	if value == nil {
		return deleteValue(k, name)
	}
	return k.SetStringValue(name, *value)
}

func writeProxy(k registry.Key, v proxySnapshot) error {
	if err := writeString(k, "ProxyServer", v.Server); err != nil {
		return err
	}
	if err := writeString(k, "ProxyOverride", v.Override); err != nil {
		return err
	}
	if err := writeString(k, "AutoConfigURL", v.PAC); err != nil {
		return err
	}
	if v.Enable == nil {
		return deleteValue(k, "ProxyEnable")
	}
	return k.SetDWordValue("ProxyEnable", *v.Enable)
}

func refreshWinINET() {
	internetSetOption := windows.NewLazySystemDLL("wininet.dll").NewProc("InternetSetOptionW")
	internetSetOption.Call(0, 39, 0, 0) // INTERNET_OPTION_SETTINGS_CHANGED
	internetSetOption.Call(0, 37, 0, 0) // INTERNET_OPTION_REFRESH
}

func enableSystemProxy(state string) error {
	failure := errors.New("无法启用 Windows 系统代理")
	snapshotPath := filepath.Join(state, "windows-proxy.json")
	if _, err := os.Stat(snapshotPath); !errors.Is(err, os.ErrNotExist) {
		return failure
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return failure
	}
	defer k.Close()
	before, err := readProxy(k)
	if err != nil {
		return failure
	}
	raw, _ := json.Marshal(before)
	if err := atomicWrite(snapshotPath, raw, 0600); err != nil {
		return failure
	}
	enable, server, bypass := uint32(1), ownProxy, "<local>;localhost;127.*;[::1]"
	active := proxySnapshot{Enable: &enable, Server: &server, Override: &bypass}
	if err := writeProxy(k, active); err != nil {
		if writeProxy(k, before) == nil {
			_ = os.Remove(snapshotPath)
		}
		refreshWinINET()
		return failure
	}
	refreshWinINET()
	return nil
}

func restoreSystemProxy(state string) error {
	failure := errors.New("无法恢复 Windows 系统代理。请检查系统代理设置")
	path := filepath.Join(state, "windows-proxy.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return failure
	}
	var before proxySnapshot
	if json.Unmarshal(raw, &before) != nil {
		return failure
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return failure
	}
	defer k.Close()
	now, err := readProxy(k)
	if err != nil {
		return failure
	}
	if now.Server != nil && *now.Server == ownProxy {
		if err := writeProxy(k, before); err != nil {
			return failure
		}
		refreshWinINET()
	}
	if err := os.Remove(path); err != nil {
		return failure
	}
	return nil
}
