//go:build !windows

package main

func enableSystemProxy(state string) error  { return nil }
func restoreSystemProxy(state string) error { return nil }
