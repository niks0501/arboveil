package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/shell"
)

const (
	sharedCommandTimeout = 5 * time.Minute // start_cmd may pull images
	sharedReadyTimeout   = time.Minute
)

// SharedStatus is one [shared_services] entry that answered.
type SharedStatus struct {
	Name string `json:"name"`
	// Started says this request ran the service's start_cmd.
	Started bool `json:"started"`
}

// sharedStack serializes starts for one main checkout, so worktrees hydrating
// together run a start_cmd once and share its failure.
type sharedStack struct {
	mu       sync.Mutex
	failures atomic.Int64
	failed   string // the settings err came from
	err      error
}

// ensureShared probes every shared service and runs, in the main checkout, the
// start_cmd of those that do not answer. Nothing ever stops them.
func (d *Daemon) ensureShared(ctx context.Context, wt *gitwt.Info, cfg *config.Config, callerEnv []string, mainEnv map[string]string) ([]SharedStatus, error) {
	if len(cfg.SharedServices) == 0 {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(cfg.SharedServices))
	out := make([]SharedStatus, len(names))
	for i, name := range names {
		out[i].Name = name
	}
	down := func() (missing []string) {
		for _, name := range names {
			if !probeShared(ctx, cfg.SharedServices[name].Ready) {
				missing = append(missing, name)
			}
		}
		return missing
	}
	if len(down()) == 0 {
		return out, nil
	}
	v, _ := d.shared.LoadOrStore(wt.MainRepoPath, &sharedStack{})
	stack := v.(*sharedStack)
	seen := stack.failures.Load()
	stack.mu.Lock()
	defer stack.mu.Unlock()
	missing := down()
	if len(missing) == 0 {
		return out, nil
	}
	settings := fmt.Sprint(cfg.SharedServices)
	// A start that failed while this request waited for it is not repeated.
	if stack.failures.Load() != seen && stack.failed == settings {
		return nil, stack.err
	}
	if err := startShared(ctx, wt, cfg, missing, sharedEnv(callerEnv, mainEnv)); err != nil {
		stack.failed, stack.err = settings, err
		stack.failures.Add(1)
		return nil, err
	}
	for i := range out {
		out[i].Started = slices.Contains(missing, out[i].Name)
	}
	return out, nil
}

func startShared(ctx context.Context, wt *gitwt.Info, cfg *config.Config, missing, env []string) error {
	fail := func(name, reason string) error {
		return aperr.New("SHARED_SERVICE_NOT_READY", fmt.Sprintf("shared service %q %s", name, reason),
			"start it from the main checkout, or set start_cmd under [shared_services."+name+"] in arboveil.toml")
	}
	// Refuse before starting anything when one of them cannot be started at all.
	for _, name := range missing {
		if cfg.SharedServices[name].StartCmd == "" {
			return fail(name, "does not answer its ready probe and has no start_cmd")
		}
	}
	ran := map[string]bool{}
	for _, name := range missing {
		command := cfg.SharedServices[name].StartCmd
		if ran[command] {
			continue
		}
		ran[command] = true
		if err := runShared(ctx, wt.MainRepoPath, command, env); err != nil {
			return fail(name, "could not be started: "+err.Error())
		}
	}
	deadline := time.Now().Add(sharedReadyTimeout)
	for _, name := range missing {
		for !probeShared(ctx, cfg.SharedServices[name].Ready) {
			if time.Now().After(deadline) || ctx.Err() != nil {
				return fail(name, "did not answer its ready probe after start_cmd ran")
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	return nil
}

// sharedEnv keeps a worktree's own values out of the stack all worktrees share,
// for a caller that is itself running inside one.
func sharedEnv(callerEnv []string, mainEnv map[string]string) []string {
	nested := slices.ContainsFunc(callerEnv, func(pair string) bool { return strings.HasPrefix(pair, "ARBOVEIL_WORKTREE=") })
	out := []string{}
	for _, pair := range callerEnv {
		k, v, _ := strings.Cut(pair, "=")
		if k == "COMPOSE_PROJECT_NAME" && strings.Contains(v, "_av_") {
			continue
		}
		if _, own := mainEnv[k]; own && nested {
			continue
		}
		out = append(out, pair)
	}
	return out
}

// runShared waits for the command, not for a server it leaves running with its output open.
func runShared(ctx context.Context, dir, command string, env []string) error {
	ctx, cancel := context.WithTimeout(ctx, sharedCommandTimeout)
	defer cancel()
	cmd := shell.Command(command)
	cmd.Dir, cmd.Env = dir, env
	output := &tail{}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	err := cmd.Wait()
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output.b)))
}

// tail keeps the last 2 KiB written, enough to say why a command failed.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - 2048; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

// probeShared makes one attempt. Any HTTP answer below 500 means the server is up.
func probeShared(ctx context.Context, probe string) bool {
	u, err := url.Parse(probe)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if u.Scheme == "tcp" {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", u.Host)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probe, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode < 500
}
