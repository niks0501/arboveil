package supervisor

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Windows launch isolation: a live service must not keep unrelated pipe writers open.
func TestWindowsLaunchIsolation(t *testing.T) {
	dir := t.TempDir()
	newJob := func() *WorktreeJob {
		job, err := newWorktreeJob()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := job.Terminate(); err != nil {
				t.Error(err)
			}
		})
		return job
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if err := windows.SetHandleInformation(windows.Handle(w.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		t.Fatal(err)
	}
	holder, err := startManagedProcess(newJob(), `node -e "setInterval(()=>{},1000)"`, dir, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Stdout().Close()
	defer holder.Stderr().Close()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	eof := make(chan error, 1)
	go func() { _, err := r.Read(make([]byte, 1)); eof <- err }()
	select {
	case err := <-eof:
		if err != io.EOF {
			t.Fatalf("unrelated pipe: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live service inherited an unrelated writer")
	}

	start := make(chan struct{})
	var batch sync.WaitGroup
	for i := range 12 {
		job := newJob()
		batch.Go(func() {
			<-start
			command := fmt.Sprintf("echo out-%d & echo err-%d 1>&2", i, i)
			cwd := dir
			if i%4 == 3 {
				cwd = filepath.Join(dir, "missing")
			}
			var p *managedProcess
			var err error
			if i%3 == 0 {
				p, err = launchWindows(job, command, cwd, os.Environ(), nil)
			} else {
				p, err = startManagedProcess(job, command, cwd, os.Environ())
			}
			if err != nil {
				if cwd == dir || !strings.Contains(err.Error(), "CreateProcessW failed") {
					t.Errorf("launch %d: %v", i, err)
				}
				return
			}
			defer p.Stdout().Close()
			defer p.Stderr().Close()
			if cwd != dir {
				t.Errorf("launch %d accepted missing directory", i)
				return
			}
			<-p.Done()
			out, outErr := io.ReadAll(p.Stdout())
			stderr, errErr := io.ReadAll(p.Stderr())
			if p.ExitCode() != 0 || outErr != nil || errErr != nil || strings.TrimSpace(string(out)) != fmt.Sprintf("out-%d", i) || strings.TrimSpace(string(stderr)) != fmt.Sprintf("err-%d", i) {
				t.Errorf("launch %d: exit %d stdout %q (%v) stderr %q (%v)", i, p.ExitCode(), out, outErr, stderr, errErr)
			}
		})
	}
	close(start)
	done := make(chan struct{})
	go func() { batch.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("sibling launch or pipe EOF blocked")
	}
	select {
	case <-holder.Done():
		t.Fatal("sibling stopped unexpectedly")
	default:
	}
}
