//go:build !windows

package main

import (
	"os"
	"strconv"
)

const defaultThermalClassRoot = "/sys/class/thermal"

func readProcessMemory(pid int) *uint64 {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return nil
	}
	return parseProcessMemory(raw)
}

func readProcessCPUTicks(pid int) (uint64, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	return parseProcessCPUTicks(raw)
}

func readTotalCPUTicks() (uint64, bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, false
	}
	return parseTotalCPUTicks(raw)
}

func readLoadAverage() *float64 {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	return parseLoadAverage(raw)
}
