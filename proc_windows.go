//go:build windows

package main

import (
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	createNewProcessGroup = 0x00000200
	createNoWindow        = 0x08000000
)

func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNewProcessGroup | createNoWindow,
	}
}

// newJobObject creates a per-command job object with KILL_ON_JOB_CLOSE. The
// whole process tree dies when the job is terminated, and also if this server
// process disappears without cleaning up (handle closed by the OS).
func newJobObject() (uintptr, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	return uintptr(h), nil
}

// assignToJob puts the child process into the job object so that killing the
// job reaches grandchildren (node.exe, cargo.exe, python.exe) too.
func assignToJob(jobObj uintptr, pid int) error {
	if jobObj == 0 {
		return nil
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(proc)
	return windows.AssignProcessToJobObject(windows.Handle(jobObj), proc)
}

var _ = sync.Once{}

func killProcessTree(j *job) {
	j.mu.Lock()
	handle := j.jobObj
	j.mu.Unlock()
	if handle != 0 {
		_ = windows.TerminateJobObject(windows.Handle(handle), 1)
		return
	}
	if j.pid <= 0 {
		return
	}
	_ = hiddenCmd(nil, "taskkill", "/T", "/F", "/PID", strconv.Itoa(j.pid)).Run()
}

func closeRawJobObject(h uintptr) {
	if h != 0 {
		_ = windows.CloseHandle(windows.Handle(h))
	}
}

func closeJobObject(j *job) {
	j.mu.Lock()
	handle := j.jobObj
	j.jobObj = 0
	j.mu.Unlock()
	if handle == 0 {
		killProcessTree(j)
		return
	}
	j.closeOnce.Do(func() {
		_ = windows.TerminateJobObject(windows.Handle(handle), 1)
		_ = windows.CloseHandle(windows.Handle(handle))
	})
}
