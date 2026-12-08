package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func TestWindowsTrayStartup(t *testing.T) {
	directory := t.TempDir()
	settings := filepath.Join(directory, "SIA 配置")
	arguments := []string{"-state", settings, "-port", "19080"}
	command := trayStartupLine(arguments)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{executable, "launch", "-background"}, arguments...)
	parsed, err := windows.DecomposeCommandLine(command)
	if err != nil || !reflect.DeepEqual(parsed, want) {
		t.Fatalf("startup command arguments = %v, want %v, error %v", parsed, want, err)
	}

	path := `Software\SIA-StartupTest-` + filepath.Base(filepath.Dir(directory))
	key, existing, err := registry.CreateKey(registry.CURRENT_USER, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	if existing {
		t.Fatal("temporary registry key already exists")
	}
	t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, path) })

	if enabled, err := trayStartupMatches(key, command); err != nil || enabled {
		t.Fatalf("initial startup state = %t, error %v", enabled, err)
	}
	if err := key.SetStringValue("OtherApp", "other.exe"); err != nil {
		t.Fatal(err)
	}
	if err := toggleTrayStartup(key, command); err != nil {
		t.Fatal(err)
	}
	if enabled, err := trayStartupMatches(key, command); err != nil || !enabled {
		t.Fatalf("startup state after enabling = %t, error %v", enabled, err)
	}
	if err := toggleTrayStartup(key, command); err != nil {
		t.Fatal(err)
	}
	if _, _, err := key.GetStringValue(trayStartupName); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("disabled startup entry still exists or could not be checked: %v", err)
	}
	if other, _, err := key.GetStringValue("OtherApp"); err != nil || other != "other.exe" {
		t.Fatalf("other startup entry = %q, error %v", other, err)
	}
}
