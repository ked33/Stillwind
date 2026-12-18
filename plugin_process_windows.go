//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

func hidePluginProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func stopPluginProcess(process *os.Process) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"), "/PID", strconv.Itoa(process.Pid), "/T", "/F")
	hidePluginProcess(cmd)
	if err := cmd.Run(); err == nil {
		return nil
	}
	return process.Kill()
}

func pluginProcessMemory(pid int) (uint64, error) {
	handle, err := syscall.OpenProcess(0x0400|0x0010, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer syscall.CloseHandle(handle)
	var counters struct {
		Size             uint32
		PageFaults       uint32
		PeakWorkingSet   uintptr
		WorkingSet       uintptr
		PeakPagedPool    uintptr
		PagedPool        uintptr
		PeakNonPagedPool uintptr
		NonPagedPool     uintptr
		Pagefile         uintptr
		PeakPagefile     uintptr
	}
	counters.Size = uint32(unsafe.Sizeof(counters))
	result, _, err := syscall.NewLazyDLL(filepath.Join(os.Getenv("SystemRoot"), "System32", "psapi.dll")).NewProc("GetProcessMemoryInfo").Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
	if result == 0 {
		return 0, err
	}
	return uint64(counters.WorkingSet), nil
}
