package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/supervisor"
)

const execUsage = "arboveil exec [--timeout <duration>] [--service <name>] [--port] [--no-hydrate] [--max-output-bytes <n> | --full-output] -- <command> [args...]"

// timeoutExitCode matches timeout(1).
const timeoutExitCode = 124

const (
	signalGrace = 2 * time.Second
	// drainGrace bounds the wait for output a process outside the tree holds open.
	drainGrace = 3 * time.Second
)

type execOptions struct {
	command   []string
	service   string
	timeout   time.Duration
	port      bool
	noHydrate bool
	maxOutput int
}

// execCommandStarted reports whether args, exec's words so far, already hold the
// first word of the command, by parseExec's rule.
func execCommandStarted(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--timeout" || a == "--service" || a == "--max-output-bytes":
			i++
		case !strings.HasPrefix(a, "-"):
			return true
		}
	}
	return false
}

// parseExec reads exec's own flags, which end at "--" or at the first word that
// is not one of them.
func parseExec(args []string) (execOptions, error) {
	o := execOptions{maxOutput: defaultMaxOutputBytes}
	invalid := func(format string, a ...any) error {
		return aperr.New("INVALID_FLAG", fmt.Sprintf(format, a...), execUsage)
	}
	separated, capped := false, false
	for _, a := range args {
		if a == "--" {
			separated = true
			break
		}
	}
	i := 0
	for ; i < len(args); i++ {
		if args[i] == "--" {
			i++
			break
		}
		name, value, inline := strings.Cut(args[i], "=")
		if inline && (name == "--port" || name == "--no-hydrate" || name == "--full-output") {
			return o, invalid("%s takes no value", name)
		}
		if capped && name == "--full-output" && o.maxOutput != 0 || name == "--max-output-bytes" && o.maxOutput == 0 {
			return o, invalid("--full-output and --max-output-bytes cannot be combined")
		}
		switch name {
		case "--port":
			o.port = true
		case "--no-hydrate":
			o.noHydrate = true
		case "--full-output":
			o.maxOutput = 0
		case "--timeout", "--service", "--max-output-bytes":
			if !inline {
				if i+1 >= len(args) || args[i+1] == "--" {
					return o, invalid("%s requires a value", name)
				}
				i++
				value = args[i]
			}
			switch name {
			case "--service":
				// A following flag such as --no-hydrate must not be taken as the name.
				if value == "" || strings.HasPrefix(value, "-") {
					return o, invalid("--service requires a service name, not %q", value)
				}
				o.service = value
			case "--timeout":
				d, err := time.ParseDuration(value)
				// Seconds past what a Duration holds would wrap to another length.
				if n, e := strconv.ParseInt(value, 10, 64); e == nil && n <= int64(math.MaxInt64/time.Second) {
					d, err = time.Duration(max(n, 0))*time.Second, nil
				}
				if err != nil || d <= 0 {
					return o, invalid("--timeout needs a positive duration such as 90s or 5m, not %q", value)
				}
				o.timeout = d
			default:
				n, err := strconv.Atoi(value)
				if err != nil || n <= 0 {
					return o, invalid("--max-output-bytes needs a positive number, not %q", value)
				}
				o.maxOutput, capped = n, true
			}
		default:
			if separated {
				return o, invalid("unknown exec flag %q", args[i])
			}
			o.command = args[i:]
			return o, nil
		}
	}
	o.command = args[i:]
	return o, nil
}

func execDir(cwd, root string) string {
	resolve := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		return p
	}
	dir := resolve(cwd)
	rel, err := filepath.Rel(resolve(root), dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return root
	}
	return dir
}

func freeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func (r *Runner) cmdExec(ctx context.Context, args []string) error {
	o, err := parseExec(args)
	if err != nil {
		return err
	}
	if len(o.command) == 0 {
		return aperr.New("EXEC_MISSING_COMMAND", "no command provided to exec", execUsage)
	}
	out, err := r.performHydrate(ctx, daemon.HydrateOptions{Exec: true, NoHydrate: o.noHydrate})
	if err != nil {
		return err
	}

	// The daemon stops the tree if this process dies before releasing the hold, so
	// cancelling ctx must not drop it.
	var leases []daemon.ExecLease
	if out.RedisDB > 0 {
		leases = append(leases, daemon.ExecLease{Worktree: out.Worktree.WorktreePath, Branch: out.Worktree.Branch, Endpoint: out.RedisEndpoint, DB: out.RedisDB})
	}
	var mail daemon.ExecMail
	if out.SMTPPort > 0 {
		mail = daemon.ExecMail{Worktree: out.Worktree.WorktreePath, Port: out.SMTPPort}
	}
	// Calls to an internal URL bypass the proxy, which would otherwise see them.
	awake := ""
	if len(out.Config.Services) > 0 {
		awake = out.Worktree.WorktreePath
	}
	hold, err := daemon.HoldExecIn(context.WithoutCancel(ctx), r.HomeDir, awake, mail, leases...)
	if err != nil {
		return err
	}
	defer hold.Release()

	// Read under the hold, so a listed service cannot then be put to sleep.
	ports, err := r.servicePorts(ctx, out)
	if err != nil {
		return err
	}
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	// Ones inherited from a service or an outer exec may be another worktree's.
	maps.DeleteFunc(envMap, func(k, _ string) bool {
		if runtime.GOOS == "windows" {
			k = strings.ToUpper(k)
		}
		return strings.HasPrefix(k, supervisor.InternalURLPrefix)
	})
	for k, v := range out.MergedEnv {
		envMap[k] = v
	}
	// Sorted as supervisor.ServiceEnv does, so colliding names resolve alike.
	for _, name := range slices.Sorted(maps.Keys(ports)) {
		k, v := supervisor.InternalURL(name, ports[name])
		envMap[k] = v
	}
	// An older daemon reports the profile without the variable.
	if out.BrowserProfileDir != "" {
		deleteVar(envMap, "ARBOVEIL_BROWSER_PROFILE_DIR")
		envMap["ARBOVEIL_BROWSER_PROFILE_DIR"] = out.BrowserProfileDir
	}
	port := 0
	if o.port {
		deleteVar(envMap, "PORT")
		if port, err = freeLoopbackPort(); err != nil {
			return aperr.Wrap(err, "EPHEMERAL_PORT_FAILED", err.Error(), "retry the command")
		}
		envMap["PORT"] = strconv.Itoa(port)
	}
	dir := execDir(r.Cwd, out.Worktree.WorktreePath)
	if o.service != "" {
		svc, ok := out.Config.Services[o.service]
		if !ok {
			names := make([]string, 0, len(out.Config.Services))
			for name := range out.Config.Services {
				names = append(names, name)
			}
			sort.Strings(names)
			return aperr.New("UNKNOWN_SERVICE", fmt.Sprintf("no service %q; configured: %s", o.service, strings.Join(names, ", ")), execUsage)
		}
		if o.port {
			// --port wins over the service's own setting, also in what refers to it.
			svc.Env = maps.Clone(svc.Env)
			deleteVar(svc.Env, "PORT")
		}
		origins := map[string]string{}
		for name := range out.Config.Services {
			origins[name] = fmt.Sprintf("http://%s.%s.%s.localhost:%d", name, out.Worktree.Slug, out.Config.Project, out.ProxyPort)
		}
		envMap = supervisor.ServiceEnv(envMap, svc, o.service, out.Worktree.Slug, port, out.Origin, origins, ports)
		if mode := out.Config.Database.Mode; mode != "" && mode != "none" && !out.Worktree.IsMain {
			if err := supervisor.CheckServiceShadow(svc, o.service, envMap, out.MergedEnv); err != nil {
				return err
			}
		}
		for k := range svc.Env {
			r.Masker.AddEnv(k, envMap[k])
		}
		dir = supervisor.ServiceDir(out.Worktree.WorktreePath, svc)
	}

	cmd := exec.Command(o.command[0], o.command[1:]...)
	cmd.Dir = dir
	for k, v := range envMap {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr *capture
	if r.JSONOut {
		stdout = newCapture(o.maxOutput, r.Masker.LongestSecret())
		stderr = newCapture(o.maxOutput, r.Masker.LongestSecret())
		cmd.Stdout, cmd.Stderr = stdout, stderr
	} else {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = r.Stdin, r.Stdout, r.Stderr
	}

	res, err := runTree(cmd, o.timeout, hold.Guard, hold.Close)
	// The error and the command line can carry credentials passed as arguments.
	if errors.Is(err, supervisor.ErrStarted) {
		return aperr.New("EXEC_FAILED", "the command started but its run could not be completed", "check what it changed before running it again")
	}
	var outdated *aperr.Error
	if errors.As(err, &outdated) {
		return outdated
	}
	if err != nil {
		return aperr.New("EXEC_FAILED", "the command could not be started", "check that the program exists and can be run")
	}
	code, reason := res.code, fmt.Sprintf("command exited with code %d", res.code)
	errCode, fix := aperr.Code("EXEC_NONZERO_EXIT"), "inspect stderr in this JSON output"
	switch {
	case res.timedOut:
		errCode, fix = "EXEC_TIMEOUT", "raise --timeout or make the command finish sooner"
		outcome := "its process tree was stopped"
		if res.incomplete {
			outcome = "some of its processes could not be stopped"
		}
		reason = fmt.Sprintf("command exceeded --timeout %s; %s", o.timeout, outcome)
	case res.unstarted:
		errCode, fix = "EXEC_INTERRUPTED", "run the command again"
		reason = "command was interrupted before it started"
	case res.interrupted && code != 0:
		errCode, fix = "EXEC_INTERRUPTED", "run the command again"
		reason = fmt.Sprintf("command was interrupted and exited with code %d", code)
	}

	if !r.JSONOut {
		if res.timedOut || res.unstarted {
			fmt.Fprintf(r.Stderr, "error [%s]: %s\n", errCode, reason)
		}
		if code != 0 {
			return silentExitError{code: code}
		}
		return nil
	}
	outText, outCut, outTotal := stdout.result(r.Masker)
	errText, errCut, errTotal := stderr.result(r.Masker)
	payload := map[string]any{
		"ok":                 code == 0,
		"exit_code":          code,
		"worktree":           r.Masker.Scrub(out.Worktree.Slug),
		"origin":             r.Masker.Scrub(out.Origin),
		"stdout":             outText,
		"stderr":             errText,
		"stdout_truncated":   outCut,
		"stderr_truncated":   errCut,
		"stdout_total_bytes": outTotal,
		"stderr_total_bytes": errTotal,
	}
	if code != 0 {
		payload["code"], payload["reason"], payload["fix_command"] = errCode, r.Masker.Scrub(reason), fix
	}
	// Not emitJSON, which scrubs every string and key again: the streams are
	// already masked and capped, and a secret can read like part of a mask or a key.
	enc := json.NewEncoder(r.Stdout)
	enc.SetEscapeHTML(false)
	if !r.Compact {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(payload); err != nil {
		return err
	}
	if code != 0 {
		return silentExitError{code: code}
	}
	return nil
}

// servicePorts is where each running service of the worktree listens.
func (r *Runner) servicePorts(ctx context.Context, h *daemon.Hydration) (map[string]int, error) {
	if len(h.Config.Services) == 0 {
		return nil, nil
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return nil, aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "run the command again")
	}
	services, err := client.Services(ctx, h.Worktree.WorktreePath)
	if err != nil {
		return nil, err
	}
	ports := map[string]int{}
	for _, s := range services {
		if s.Status == "running" {
			ports[s.Name] = s.Port
		}
	}
	return ports, nil
}

// deleteVar removes name, in any spelling on Windows, which reads them all as
// one variable.
func deleteVar(env map[string]string, name string) {
	maps.DeleteFunc(env, func(k, _ string) bool {
		return k == name || runtime.GOOS == "windows" && strings.EqualFold(k, name)
	})
}

type execResult struct {
	code                  int
	timedOut, interrupted bool
	// incomplete means some process could not be stopped.
	incomplete bool
	// unstarted means a signal came first, so the command never ran.
	unstarted bool
}

// errCancelled is a signal that arrived before the command was started.
type errCancelled struct{ sig os.Signal }

func (e errCancelled) Error() string { return "cancelled before start: " + e.sig.String() }

// guardOrCancel is guard, giving up through abandon when a signal arrives before
// the command is started.
func guardOrCancel(guard func(supervisor.Owned) error, abandon func(), signals <-chan os.Signal) func(supervisor.Owned) error {
	return func(o supervisor.Owned) error {
		if o.PID != 0 {
			return guard(o)
		}
		answered := make(chan error, 1)
		go func() { answered <- guard(o) }()
		var err error
		select {
		case sig := <-signals:
			abandon()
			<-answered
			return errCancelled{sig}
		case err = <-answered:
		}
		select {
		case sig := <-signals:
			return errCancelled{sig}
		default:
			return err
		}
	}
}

// runTree runs cmd to completion, stopping its whole process tree on a timeout
// or a signal. An error means the command did not run, unless it is ErrStarted.
// abandon makes a guard that is still waiting give up.
func runTree(cmd *exec.Cmd, timeout time.Duration, guard func(supervisor.Owned) error, abandon func()) (execResult, error) {
	var res execResult
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	// At a terminal Ctrl+C belongs to the program being typed at, while a signal
	// sent to us is obeyed. Given the terminal, the program alone gets what is
	// typed. --json has no stdin and is for callers that expect to be obeyed.
	tree, err := supervisor.StartTree(cmd, guardOrCancel(guard, abandon, signals))
	var cancelled errCancelled
	if errors.As(err, &cancelled) {
		res.interrupted, res.unstarted, res.code = true, true, 1
		if s, ok := cancelled.sig.(syscall.Signal); ok {
			res.code = 128 + int(s)
		}
		return res, nil
	}
	if err != nil {
		return res, err
	}
	defer tree.Close()
	handoff := tree.HoldsTerminal()
	done := make(chan error, 1)
	go func() { done <- tree.Wait(cmd) }()

	var expired, grace, drained <-chan time.Time
	if timeout > 0 {
		expired = time.After(timeout)
	}
	var stopSignal os.Signal
	// typed: Ctrl+C was typed where the terminal does not deliver it to the
	// command. ended: SIGINT killed the command.
	forced, typed, ended := false, false, false
	stop := func() {
		if err := tree.Kill(); err != nil {
			res.incomplete = true
			fmt.Fprintf(os.Stderr, "arboveil: could not stop every process: %v\n", err)
		}
	}
	kill := func() {
		forced = true
		stop()
		expired, grace, drained = nil, nil, time.After(drainGrace)
	}
wait:
	for {
		select {
		case err = <-done:
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				release(tree)
				return res, fmt.Errorf("%w: %v", supervisor.ErrStarted, err)
			}
			res.code = supervisor.ExitCode(cmd.ProcessState)
			ended = supervisor.EndedByInterrupt(cmd.ProcessState)
			break wait
		case <-drained:
			break wait
		case <-expired:
			res.timedOut = true
			kill()
		case sig := <-signals:
			// Typed, it is the command's to handle.
			if sig == os.Interrupt && tree.Typed() {
				typed = true
				continue
			}
			res.interrupted, stopSignal = true, sig
			if grace != nil {
				kill()
			} else if !forced {
				tree.Signal(sig)
				grace = time.After(signalGrace)
			}
		case <-grace:
			kill()
		}
	}

	// The command can exit before its signal is read. Stop delivers what is on its
	// way; the other channel keeps a later one from ending us while we clean up.
	late := make(chan os.Signal, 1)
	signal.Notify(late, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(late)
	signal.Stop(signals)
	select {
	case sig := <-signals:
		if sig == os.Interrupt && tree.Typed() {
			typed = true
		} else {
			res.interrupted, stopSignal = true, sig
		}
	default:
	}
	// Ctrl+C that ended the command reached none of its other groups. One that
	// caught it and exited by itself leaves what it started running. Windows
	// names no signal in an exit status, so any Ctrl+C counts there.
	ctrlC := ended && (handoff || typed) || typed && runtime.GOOS == "windows"

	switch {
	case res.timedOut:
		res.code = timeoutExitCode
	case res.interrupted && forced:
		if s, ok := stopSignal.(syscall.Signal); ok {
			res.code = 128 + int(s)
		}
	}
	switch {
	case ctrlC:
		// The command may have handled Ctrl+C while a grandchild ignored it.
		stop()
	case !res.timedOut && !res.interrupted:
		release(tree)
	case !forced:
		// The command left on its own; its grandchildren may not have.
		stop()
	}
	return res, nil
}

// release leaves running what the command left behind, saying if it could not.
func release(tree *supervisor.Tree) {
	if err := tree.Release(); err != nil {
		fmt.Fprintf(os.Stderr, "arboveil: processes the command left behind will not outlive it: %v\n", err)
	}
}
