//go:build windows

package upstream

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// startNewGroup does nothing on Windows: the child joins a job object once
// it has started (see newProcGroup).
func startNewGroup(*exec.Cmd) {}

// procGroup is a started stdio child and the job object holding it and
// every process it starts. The job is created with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so closing its last handle (release,
// or the daemon exiting for any reason) kills everything in it.
//
// Known gaps, untested because CI and development run on unix:
//   - The child is assigned to the job just after it starts, so a process
//     it starts in that window escapes the job.
//   - Windows has no group-wide terminate signal, so stopping skips
//     straight from the closed stdin to TerminateJobObject.
//   - If the job can't be set up (say the daemon runs in a job that forbids
//     nesting), job is zero and only the child itself is killed.
type procGroup struct {
	proc *os.Process
	job  windows.Handle
}

// newProcGroup puts p in a new kill-on-close job object. On failure it
// still returns a usable procGroup that stops p alone.
func newProcGroup(p *os.Process) (*procGroup, error) {
	g := &procGroup{proc: p}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return g, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	//nolint:gosec // G103: the Win32 API takes the struct by pointer.
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return g, fmt.Errorf("set job object limits: %w", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(p.Pid)) //nolint:gosec // G115: a PID fits in a DWORD.
	if err != nil {
		_ = windows.CloseHandle(job)
		return g, fmt.Errorf("open stdio child: %w", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		_ = windows.CloseHandle(job)
		return g, fmt.Errorf("assign stdio child to job object: %w", err)
	}
	g.job = job
	return g, nil
}

// terminate is unsupported: Windows has no signal asking a process tree to
// exit.
func (g *procGroup) terminate() error { return errors.ErrUnsupported }

// kill terminates every process in the job, or the child alone if it has
// no job.
func (g *procGroup) kill() error {
	if g.job == 0 {
		return g.proc.Kill()
	}
	return windows.TerminateJobObject(g.job, 1)
}

// alive reports whether the job may still hold processes. Telling for sure
// would take a job query; since stopping goes straight to kill, which is
// harmless on an empty job, a job is taken to be alive until released.
func (g *procGroup) alive() bool { return g.job != 0 }

// release closes the job, which kills anything still in it.
func (g *procGroup) release() {
	if g.job != 0 {
		_ = windows.CloseHandle(g.job)
		g.job = 0
	}
}
