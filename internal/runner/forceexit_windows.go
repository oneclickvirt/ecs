//go:build windows

package runner

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IsolateProcessGroup is unnecessary on Windows; child cleanup uses the
// platform process termination behavior.
func IsolateProcessGroup() {}

func forceExit(code int) {
	runExitCleanup()
	StopBenchmarkChildren()
	os.Exit(code)
}

// StopBenchmarkChildren terminates only descendants whose creation times
// agree with the snapshot. Windows can reuse a dead parent's PID.
func StopBenchmarkChildren() {
	root := os.Getpid()
	var captured windows.Filetime
	windows.GetSystemTimeAsFileTime(&captured)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snapshot)
	var proc windows.ProcessEntry32
	proc.Size = uint32(unsafe.Sizeof(proc))
	parents := make(map[int]int)
	for err = windows.Process32First(snapshot, &proc); err == nil; err = windows.Process32Next(snapshot, &proc) {
		parents[int(proc.ProcessID)] = int(proc.ParentProcessID)
	}
	children := descendantsFromParents(root, parents)
	created := make(map[int]int64)
	handles := make(map[int]windows.Handle)
	var start, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &start, &exit, &kernel, &user) != nil {
		return
	}
	created[root] = start.Nanoseconds()
	for i := len(children) - 1; i >= 0; i-- {
		pid := children[i]
		parentStart, ok := created[parents[pid]]
		if !ok {
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
		if err != nil {
			continue
		}
		if windows.GetProcessTimes(handle, &start, &exit, &kernel, &user) != nil || start.Nanoseconds() < parentStart || start.Nanoseconds() > captured.Nanoseconds() {
			windows.CloseHandle(handle)
			continue
		}
		created[pid], handles[pid] = start.Nanoseconds(), handle
	}
	for _, pid := range children {
		if handle, ok := handles[pid]; ok {
			_ = windows.TerminateProcess(handle, 1)
			_ = windows.CloseHandle(handle)
		}
	}
}

// ForceExit terminates the process at the global hard deadline.
func ForceExit(code int) { forceExit(code) }
