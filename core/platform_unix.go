//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

const connectionRefused = syscall.ECONNREFUSED

func setupProcess(cmd *exec.Cmd) {}
func reportError(err error)      {}

func startDetachedUpdate(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func launchTray(options) (bool, error)   { return false, nil }
func shutdownTray(options) (bool, error) { return false, nil }

func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
