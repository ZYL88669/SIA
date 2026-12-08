//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const connectionRefused = windows.WSAECONNREFUSED

func startDetachedUpdate(_ *exec.Cmd) error { return syscall.EINVAL }

func setupProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func reportError(err error) {
	// A supervisor launched in the background reports failures through the launcher.
	if len(os.Args) > 1 && os.Args[1] != "launch" {
		return
	}
	message, err := windows.UTF16PtrFromString(err.Error())
	if err != nil {
		return
	}
	title, _ := windows.UTF16PtrFromString("SIA")
	proc := windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")
	proc.Call(0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), 0x10)
}

func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
