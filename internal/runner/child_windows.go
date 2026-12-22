//go:build windows

package runner

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// killedStatus is the exit code a killed child's tree gets: 128 + SIGKILL, as
// on Unix, so run reports a kill the same way everywhere.
const killedStatus = 137

// sysChild is the child's job object. Windows has no process groups: killing
// the child alone would leave what it started running (npm.cmd's node, a
// shell's command), so the child starts suspended, joins a job, and only then
// runs; everything it starts joins the job too, and kill ends the job.
type sysChild struct {
	mu  sync.Mutex
	job windows.Handle
}

func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
}

// attach puts the suspended child in a new job and resumes it. A child that
// can't join a job still runs (kill then reaches it alone); one that can't be
// resumed is killed, and its error returned.
func (s *sysChild) attach(cmd *exec.Cmd) error {
	pid := uint32(cmd.Process.Pid)
	if job, err := newJob(pid); err == nil {
		s.job = job
	}
	if err := resume(pid); err != nil {
		s.kill()
		cmd.Process.Kill()
		return fmt.Errorf("resuming %s: %w", cmd.Path, err)
	}
	return nil
}

func newJob(pid uint32) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err == nil {
		err = windows.AssignProcessToJobObject(job, p)
		windows.CloseHandle(p)
	}
	if err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// resume resumes the threads of a process created suspended (it has one).
func resume(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := false
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(th)
		windows.CloseHandle(th)
		if err != nil {
			return err
		}
		resumed = true
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return err
	}
	if !resumed {
		return errors.New("no thread to resume")
	}
	return nil
}

// kill ends the child's job, so the whole tree exits with killedStatus. It
// reports false when there is no job, for the caller to kill the child.
func (s *sysChild) kill() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == 0 {
		return false
	}
	return windows.TerminateJobObject(s.job, killedStatus) == nil
}

// close closes the job's handle. It doesn't end the job: what the child left
// running keeps running, as on Unix.
func (s *sysChild) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != 0 {
		windows.CloseHandle(s.job)
		s.job = 0
	}
}
