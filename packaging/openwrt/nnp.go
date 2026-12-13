//go:build linux

package main

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
)

func main() {
	if len(os.Args) < 2 || os.Getuid() != 998 || os.Getgid() != 998 {
		fmt.Fprintln(os.Stderr, "proxy-lab: expected the dedicated uid and gid 998")
		os.Exit(1)
	}
	// no_new_privs applies to the calling thread and survives execve.
	runtime.LockOSThread()
	const prSetNoNewPrivs = 38
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
	if errno != 0 {
		fmt.Fprintln(os.Stderr, "proxy-lab: setting no_new_privs:", errno)
		os.Exit(1)
	}
	if err := syscall.Exec(os.Args[1], os.Args[1:], os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "proxy-lab: starting application:", err)
		os.Exit(1)
	}
}
