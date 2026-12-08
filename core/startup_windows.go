package main

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const trayStartupKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const trayStartupName = "SIA"

func trayStartupLine(args []string) string {
	executable, err := os.Executable()
	if err != nil {
		return ""
	}
	command := "\"" + executable + "\" launch -background"
	if len(args) != 0 {
		command += " " + windows.ComposeCommandLine(args)
	}
	return command
}

func trayStartupMatches(key registry.Key, command string) (bool, error) {
	current, _, err := key.GetStringValue(trayStartupName)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return strings.EqualFold(current, command), err
}

func readTrayStartup(command string) (bool, error) {
	if command == "" {
		return false, errors.New("无法获取 SIA 程序路径")
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, trayStartupKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer key.Close()
	return trayStartupMatches(key, command)
}

func toggleTrayStartup(key registry.Key, command string) error {
	enabled, err := trayStartupMatches(key, command)
	if err != nil {
		return err
	}
	if enabled {
		return key.DeleteValue(trayStartupName)
	}
	return key.SetStringValue(trayStartupName, command)
}

func changeTrayStartup(command string) error {
	if command == "" {
		return errors.New("无法获取 SIA 程序路径")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, trayStartupKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return toggleTrayStartup(key, command)
}
