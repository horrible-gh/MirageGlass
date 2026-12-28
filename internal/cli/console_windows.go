package cli

import (
	"os"
	"syscall"
	"unsafe"
)

// consoleState reports whether the input is a console, how many processes share
// that console, and the file name of the program that started this one.
func consoleState() (interactive bool, processes int, parent string) {
	var mode uint32
	if syscall.GetConsoleMode(syscall.Handle(os.Stdin.Fd()), &mode) != nil {
		return false, 0, ""
	}
	var list [2]uint32
	query := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleProcessList")
	total, _, _ := query.Call(uintptr(unsafe.Pointer(&list[0])), uintptr(len(list)))
	return true, int(total), parentProgram()
}

// parentProgram returns an empty name when the parent has already ended.
func parentProgram() string {
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(snapshot)
	parent := uint32(os.Getppid())
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = syscall.Process32First(snapshot, &entry); err == nil; err = syscall.Process32Next(snapshot, &entry) {
		if entry.ProcessID == parent {
			return syscall.UTF16ToString(entry.ExeFile[:])
		}
	}
	return ""
}
