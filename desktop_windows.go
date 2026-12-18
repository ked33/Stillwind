package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var desktopElevateAfterQuit atomic.Bool

func prepareDesktopElevation() error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("Stillwind 已经以管理员身份运行")
	}
	desktopElevateAfterQuit.Store(true)
	return nil
}

// Called after nsgo.Run returns: releasing the single-instance claim before
// launching avoids handing the elevated launch back to the retiring process.
func desktopAfterRun() error {
	if !desktopElevateAfterQuit.Swap(false) {
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	var arguments []string
	for _, argument := range os.Args[1:] {
		arguments = append(arguments, syscall.EscapeArg(argument))
	}
	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return err
	}
	params, err := windows.UTF16PtrFromString(strings.Join(arguments, " "))
	if err != nil {
		return err
	}
	directory, err := windows.UTF16PtrFromString(filepath.Dir(executable))
	if err != nil {
		return err
	}
	result, _, _ := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteW").Call(0,
		uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(directory)), 1)
	if result <= 32 {
		return errors.New("无法以管理员身份重新启动 Stillwind")
	}
	return nil
}
