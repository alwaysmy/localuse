//go:build !windows

package main

import "syscall"

func sysProcAttr() *syscall.SysProcAttr {
	return nil
}

func newJobObject() (uintptr, error) { return 0, nil }

func assignToJob(jobObj uintptr, pid int) error { return nil }

func killProcessTree(j *job) {
	if j.pid <= 0 {
		return
	}
	_ = syscall.Kill(-j.pid, syscall.SIGKILL)
}

func closeRawJobObject(uintptr) {}

func closeJobObject(j *job) {}
