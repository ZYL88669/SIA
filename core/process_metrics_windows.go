package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const defaultThermalClassRoot = ""

var (
	metricsKernel32      = windows.NewLazySystemDLL("kernel32.dll")
	getProcessMemoryInfo = metricsKernel32.NewProc("K32GetProcessMemoryInfo")
	getSystemTimes       = metricsKernel32.NewProc("GetSystemTimes")
)

type processMemoryCounters struct {
	Size                    uint32
	PageFaultCount          uint32
	PeakWorkingSetSize      uintptr
	WorkingSetSize          uintptr
	QuotaPeakPagedPoolUsage uintptr
	QuotaPagedPoolUsage     uintptr
	QuotaPeakNonPagedPool   uintptr
	QuotaNonPagedPool       uintptr
	PagefileUsage           uintptr
	PeakPagefileUsage       uintptr
}

func readProcessMemory(pid int) *uint64 {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(process)
	var counters processMemoryCounters
	counters.Size = uint32(unsafe.Sizeof(counters))
	ok, _, _ := getProcessMemoryInfo.Call(uintptr(process), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
	if ok == 0 {
		return nil
	}
	bytes := uint64(counters.WorkingSetSize)
	return &bytes
}

func readProcessCPUTicks(pid int) (uint64, bool) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(process)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(process, &created, &exited, &kernel, &user); err != nil {
		return 0, false
	}
	return filetimeTicks(kernel) + filetimeTicks(user), true
}

func readTotalCPUTicks() (uint64, bool) {
	var kernel, user windows.Filetime
	ok, _, _ := getSystemTimes.Call(0, uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	return filetimeTicks(kernel) + filetimeTicks(user), ok != 0
}

func filetimeTicks(value windows.Filetime) uint64 {
	return uint64(value.HighDateTime)<<32 | uint64(value.LowDateTime)
}

func readLoadAverage() *float64 {
	return nil
}
