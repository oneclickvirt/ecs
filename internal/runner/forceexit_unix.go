//go:build !windows

package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"
)

// IsolateProcessGroup keeps hard-deadline cleanup from killing the invoking
// shell while ensuring ordinary benchmark children inherit our process group.
func IsolateProcessGroup() {
	// Moving an interactive process out of the terminal's foreground process
	// group causes the kernel to stop it with SIGTTIN as soon as Bubble Tea
	// reads /dev/tty. Keep interactive invocations in the caller's foreground
	// group; non-interactive runs still get an isolated group for hard cleanup.
	if isTerminal(int(os.Stdin.Fd())) || isTerminal(int(os.Stdout.Fd())) || isTerminal(int(os.Stderr.Fd())) {
		return
	}
	if syscall.Getpgrp() != os.Getpid() {
		_ = syscall.Setpgid(0, 0)
	}
}

func isTerminal(fd int) bool {
	return term.IsTerminal(fd)
}

// forceExit kills both descendants and the process group. Some third-party
// benchmarks create their own process group, so group cleanup alone can leave
// a process holding an SSH stdout pipe open after goecs exits.
func forceExit(code int) {
	runExitCleanup()
	pid := os.Getpid()
	StopBenchmarkChildren()
	pgid, err := syscall.Getpgid(os.Getpid())
	if err == nil && pgid == pid {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	os.Exit(code)
}

// StopBenchmarkChildren releases benchmark processes still holding the CLI's
// terminal or report pipes after cancellation, including detached process groups.
func StopBenchmarkChildren() {
	for _, pid := range descendantPIDs(os.Getpid()) {
		proc, err := os.FindProcess(pid)
		if err == nil {
			_ = proc.Kill()
			_ = proc.Release()
		}
	}
}

func descendantPIDs(root int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		// macOS and FreeBSD may have no procfs mounted.
		data, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
		if err != nil {
			return nil
		}
		parents := make(map[int]int)
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			pid, pidErr := strconv.Atoi(fields[0])
			parent, parentErr := strconv.Atoi(fields[1])
			if pidErr == nil && parentErr == nil && pid > 0 {
				parents[pid] = parent
			}
		}
		return descendantsFromParents(root, parents)
	}
	parents := make(map[int]int, len(entries))
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		parent, ok := parseProcStatParent(data)
		if ok {
			parents[pid] = parent
		}
	}
	return descendantsFromParents(root, parents)
}

func parseProcStatParent(data []byte) (int, bool) {
	closing := strings.LastIndex(string(data), ") ")
	if closing < 0 {
		return 0, false
	}
	fields := strings.Fields(string(data[closing+2:]))
	if len(fields) < 2 {
		return 0, false
	}
	parent, err := strconv.Atoi(fields[1])
	return parent, err == nil && parent >= 0
}

// ForceExit terminates this process and any benchmark subprocesses at the
// global hard deadline.
func ForceExit(code int) { forceExit(code) }
