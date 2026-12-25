//go:build windows

package supervisor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows os.Pipe creates inheritable handles. Hold the gate from before pipe
// creation through closure of every parent copy of the child ends. Only
// launches with explicit inheritance lists may share it.
var spawnMu sync.RWMutex

var errHandleList = errors.New("child handle list unavailable")

// WorktreeJob wraps a Win32 Job Object configured with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
// Closing the job handle terminates every assigned process and all of its descendants.
type WorktreeJob struct {
	mu     sync.Mutex
	handle windows.Handle
	closed bool
}

func newWorktreeJob() (*WorktreeJob, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObjectW failed: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("SetInformationJobObject(KILL_ON_JOB_CLOSE) failed: %w", err)
	}
	return &WorktreeJob{handle: h}, nil
}

func (j *WorktreeJob) Terminate() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return nil
	}
	termErr := windows.TerminateJobObject(j.handle, 1)
	if termErr != nil {
		// Keep the handle open and unclosed so retries re-attempt termination instead of returning nil.
		return termErr
	}
	j.closed = true
	closeErr := windows.CloseHandle(j.handle)
	j.handle = 0
	return closeErr
}

type managedProcess struct {
	pid      int
	procH    windows.Handle
	stdoutR  *os.File
	stderrR  *os.File
	done     chan struct{}
	exitCode int
	waitErr  error
}

func startManagedProcess(job *WorktreeJob, command, dir string, env []string) (*managedProcess, error) {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err == nil {
		proc, err := launchWindows(job, command, dir, env, attrs)
		attrs.Delete()
		if err != errHandleList {
			return proc, err
		}
	}
	// List setup failed before CreateProcess. Recreate pipes under exclusive
	// access; never retry a launch that may have started a process.
	return launchWindows(job, command, dir, env, nil)
}

func launchWindows(job *WorktreeJob, command, dir string, env []string, attrs *windows.ProcThreadAttributeListContainer) (*managedProcess, error) {
	if attrs == nil {
		spawnMu.Lock()
		defer spawnMu.Unlock()
	} else {
		spawnMu.RLock()
		defer spawnMu.RUnlock()
	}

	job.mu.Lock()
	// Keep the job handle valid through assignment and resume, even during stop.
	defer job.mu.Unlock()
	if job.closed || job.handle == 0 {
		return nil, fmt.Errorf("worktree job object is closed")
	}
	jobH := job.handle

	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, err
	}
	nulIn, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return nil, err
	}

	for _, f := range []*os.File{outR, errR, outW, errW, nulIn} {
		inherit := uint32(windows.HANDLE_FLAG_INHERIT)
		if f == outR || f == errR {
			inherit = 0
		}
		if err := windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, inherit); err != nil {
			cleanupChildPipes(outR, outW, errR, errW, nulIn)
			return nil, fmt.Errorf("SetHandleInformation failed: %w", err)
		}
	}
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = `C:\Windows\System32\cmd.exe`
	}
	// /d disables AutoRun registry commands; /s /c executes the exact command string.
	cmdLine := fmt.Sprintf(`"%s" /d /s /c "%s"`, comspec, command)
	// Preserve the original Windows argument quoting; scripts and shell operators still need cmd.
	if !needsShell(command) {
		if argv, e := windows.DecomposeCommandLine(command); e == nil && len(argv) > 0 {
			name := argv[0]
			if strings.ContainsAny(name, "/\\") && !filepath.IsAbs(name) {
				name = filepath.Join(dir, name)
			}
			if path, e := exec.LookPath(name); e == nil && strings.EqualFold(filepath.Ext(path), ".exe") {
				comspec = path
				cmdLine = command
			}
		}
	}
	appUTF16, err := windows.UTF16PtrFromString(comspec)
	if err != nil {
		cleanupChildPipes(outR, outW, errR, errW, nulIn)
		return nil, err
	}
	cmdUTF16, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		cleanupChildPipes(outR, outW, errR, errW, nulIn)
		return nil, err
	}
	var dirUTF16 *uint16
	if dir != "" {
		dirUTF16, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			cleanupChildPipes(outR, outW, errR, errW, nulIn)
			return nil, err
		}
	}
	envBlock := buildWindowsEnvBlock(env)

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si.StartupInfo))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput = windows.Handle(nulIn.Fd())
	si.StdOutput = windows.Handle(outW.Fd())
	si.StdErr = windows.Handle(errW.Fd())

	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT)

	if attrs != nil {
		handles := [3]windows.Handle{si.StdInput, si.StdOutput, si.StdErr}
		if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
			cleanupChildPipes(outR, outW, errR, errW, nulIn)
			return nil, errHandleList
		}
		si.Cb = uint32(unsafe.Sizeof(si))
		si.ProcThreadAttributeList = attrs.List()
		flags |= windows.EXTENDED_STARTUPINFO_PRESENT
	}
	err = windows.CreateProcess(
		appUTF16,
		cmdUTF16,
		nil,
		nil,
		true,
		flags,
		&envBlock[0],
		dirUTF16,
		&si.StartupInfo,
		&pi,
	)
	// Always close child-side pipe ends in the parent immediately after CreateProcess.
	_ = outW.Close()
	_ = errW.Close()
	_ = nulIn.Close()

	if err != nil {
		_ = outR.Close()
		_ = errR.Close()
		return nil, fmt.Errorf("CreateProcessW failed: %w", err)
	}

	// Assign the suspended primary process to the Job Object BEFORE its first instruction runs,
	// eliminating any race window where a child could spawn an untracked grandchild.
	if assignErr := windows.AssignProcessToJobObject(jobH, pi.Process); assignErr != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		_ = outR.Close()
		_ = errR.Close()
		return nil, fmt.Errorf("AssignProcessToJobObject failed: %w", assignErr)
	}

	if _, resumeErr := windows.ResumeThread(pi.Thread); resumeErr != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		_ = outR.Close()
		_ = errR.Close()
		return nil, fmt.Errorf("ResumeThread failed: %w", resumeErr)
	}
	_ = windows.CloseHandle(pi.Thread)

	mp := &managedProcess{
		pid:     int(pi.ProcessId),
		procH:   pi.Process,
		stdoutR: outR,
		stderrR: errR,
		done:    make(chan struct{}),
	}

	go func() {
		defer close(mp.done)
		defer windows.CloseHandle(mp.procH)
		_, werr := windows.WaitForSingleObject(mp.procH, windows.INFINITE)
		if werr != nil {
			mp.waitErr = werr
			mp.exitCode = -1
			return
		}
		var code uint32
		if gerr := windows.GetExitCodeProcess(mp.procH, &code); gerr != nil {
			mp.waitErr = gerr
			mp.exitCode = -1
			return
		}
		mp.exitCode = int(code)
	}()

	return mp, nil
}

func (p *managedProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *managedProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *managedProcess) PID() int              { return p.pid }
func (p *managedProcess) Identity() string      { return "" }
func (p *managedProcess) Done() <-chan struct{} { return p.done }
func (p *managedProcess) ExitCode() int         { return p.exitCode }

func (p *managedProcess) Kill() error {
	// Job termination handles the whole tree; this is a fallback for single-process stop.
	return nil
}

// IsPIDAlive reports whether a Windows process with pid is currently running.
func IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

func cleanupChildPipes(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

func buildWindowsEnvBlock(env []string) []uint16 {
	dedup := make(map[string]string, len(env))
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		dedup[strings.ToUpper(k)] = kv
	}
	keys := make([]string, 0, len(dedup))
	for k := range dedup {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var block []uint16
	for _, k := range keys {
		block = append(block, utf16.Encode([]rune(dedup[k]))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	block = append(block, 0)
	return block
}

// Quoted operators in an argument (for example node -e) are data. Percent
// expansion and line breaks, on the other hand, still require the interpreter.
func needsShell(command string) bool {
	quoted := false
	for _, c := range command {
		switch c {
		case '"':
			quoted = !quoted
		case '%', '!', '\r', '\n':
			return true
		case '&', '|', '<', '>', '^', '(', ')':
			if !quoted {
				return true
			}
		}
	}
	return quoted
}
