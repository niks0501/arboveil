package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/notify"
	"github.com/niks0501/arboveil/internal/redact"
)

const maxLogLinesPerService = 1000

// What is kept of a service after its session ends, so that 15 stopped
// worktrees cost little memory.
const (
	maxPostMortemLines     = 200
	maxPostMortemLineBytes = 2048
)

var errorLine = regexp.MustCompile(`(?i)\b(\w*error|\w*exception|panic|fatal|traceback|unhandled)\b`)

// LooksLikeError reports whether a line reads as one reporting a failure.
func LooksLikeError(line string) bool { return errorLine.MatchString(line) }

// DetachedEnv tells a daemon that it was launched to run on its own.
const DetachedEnv = "ARBOVEIL_DAEMON_DETACHED"

// withoutDetached keeps a command from passing as a daemon launched on its own.
func withoutDetached(env []string) []string {
	return slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		// Windows reads a variable by any casing of its name.
		return name == DetachedEnv || runtime.GOOS == "windows" && strings.EqualFold(name, DetachedEnv)
	})
}

// Owned names one foreground command's tree to whoever is to stop it should the
// process that started it die first.
type Owned struct {
	PID      int
	Identity string
	Mark     string
	Group    int
}

// LogLine is one timestamped stdout or stderr line captured from a supervised service.
type LogLine struct {
	Timestamp time.Time `json:"timestamp"`
	Stream    string    `json:"stream"` // "stdout" | "stderr"
	Service   string    `json:"service"`
	Line      string    `json:"line"`
	// Exited marks a line of a process that no longer runs.
	Exited bool `json:"exited_session,omitempty"`
}

type logRing struct {
	mu      sync.RWMutex
	lines   []LogLine
	retired bool
	added   func()
}

// retire shrinks the ring to its post-mortem size. It stays writable, because
// the pipes of a stopped process may still be draining.
func (r *logRing) retire() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retired = true
	kept := slices.Clone(r.lines[max(0, len(r.lines)-maxPostMortemLines):])
	for i := range kept {
		kept[i].Line = clipLine(kept[i].Line)
	}
	r.lines = kept
}

func clipLine(s string) string {
	if len(s) <= maxPostMortemLineBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxPostMortemLineBytes], "") + "..."
}

func (r *logRing) append(ll LogLine) {
	r.mu.Lock()
	limit := maxLogLinesPerService
	if r.retired {
		limit, ll.Line = maxPostMortemLines, clipLine(ll.Line)
	}
	if len(r.lines) >= limit {
		r.lines = append(r.lines[1:], ll)
	} else {
		r.lines = append(r.lines, ll)
	}
	r.mu.Unlock()
	if r.added != nil {
		r.added()
	}
}

func (r *logRing) tail(n int, stderrOnly bool) []LogLine {
	r.mu.RLock()
	defer r.mu.RUnlock()
	filtered := make([]LogLine, 0, len(r.lines))
	for _, l := range r.lines {
		if stderrOnly && l.Stream != "stderr" {
			continue
		}
		filtered = append(filtered, l)
	}
	if n > 0 && len(filtered) > n {
		filtered = filtered[len(filtered)-n:]
	}
	return filtered
}

// stderrWindow is what stderr said in the window. A service that reports its
// errors on stdout instead gives those lines, marked as such.
func (r *logRing) stderrWindow(from, to time.Time) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out, stdout []string
	for _, l := range r.lines {
		if l.Timestamp.Before(from) || l.Timestamp.After(to) {
			continue
		}
		if l.Stream == "stderr" {
			out = append(out, l.Line)
		} else if LooksLikeError(l.Line) {
			stdout = append(stdout, "[stdout] "+l.Line)
		}
	}
	if len(out) == 0 {
		return stdout
	}
	return out
}

func (r *logRing) matchesRegex(re *regexp.Regexp) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, l := range r.lines {
		if re.MatchString(l.Line) {
			return true
		}
	}
	return false
}

// ServiceStatus describes one running or exited supervised service.
type ServiceStatus struct {
	Name      string `json:"name"`
	PID       int    `json:"pid"`
	Port      int    `json:"port"`
	Route     string `json:"route"`
	HMR       bool   `json:"hmr"`
	Origin    string `json:"origin"`
	ReadyURL  string `json:"ready_url"`
	Status    string `json:"status"` // "running" | "exited"
	ExitCode  int    `json:"exit_code,omitempty"`
	StartedAt string `json:"started_at"`
	// Identity tells the process apart from a later one with the same PID.
	Identity string `json:"-"`
}

type runningService struct {
	name      string
	cfg       config.ServiceConfig
	proc      *managedProcess
	port      int
	origin    string
	readyURL  string
	startedAt time.Time
	logs      *logRing
}

type worktreeGroup struct {
	worktreeKey string
	job         *WorktreeJob
	services    map[string]*runningService
}

// StartOptions configures launching all services of a worktree.
type StartOptions struct {
	WorktreeKey  string
	WorktreePath string
	Project      string
	Slug         string
	ProxyPort    int
	Config       *config.Config
	BaseEnv      map[string]string
	// Main marks the main checkout, whose database settings are the user's own.
	Main    bool
	Timeout time.Duration
}

// Manager supervises all worktree process trees inside the arboveil daemon.
type Manager struct {
	mu            sync.Mutex
	groups        map[string]*worktreeGroup
	reservedPorts map[int]struct{}
	masker        *redact.Masker
	// past holds each stopped service's last lines, by worktree and service,
	// until a healthy start or a clean.
	past    map[string]map[string]*logRing
	changed notify.Hub
}

// NewManager creates a process supervisor manager.
func NewManager(masker *redact.Masker) *Manager {
	if masker == nil {
		masker = redact.NewMasker()
	}
	return &Manager{
		groups:        make(map[string]*worktreeGroup),
		reservedPorts: make(map[int]struct{}),
		masker:        masker,
		past:          make(map[string]map[string]*logRing),
	}
}

// Changed is closed when a service of the worktree next writes a line.
func (m *Manager) Changed(worktreeKey string) <-chan struct{} {
	return m.changed.Changed(worktreeKey)
}

// Forget drops what is kept of a worktree's ended sessions.
func (m *Manager) Forget(worktreeKey string) {
	m.mu.Lock()
	delete(m.past, worktreeKey)
	m.mu.Unlock()
}

// allocateEphemeralPort asks the OS for an unused loopback port right before process launch,
// preventing hydrate-to-boot TOCTOU collisions across concurrent worktrees.
func (m *Manager) allocateEphemeralPort() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for attempt := 0; attempt < 32; attempt++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		if _, taken := m.reservedPorts[port]; !taken {
			m.reservedPorts[port] = struct{}{}
			return port, nil
		}
	}
	return 0, fmt.Errorf("failed to allocate unique ephemeral port after 32 attempts")
}

func (m *Manager) releasePort(port int) {
	if port <= 0 {
		return
	}
	m.mu.Lock()
	delete(m.reservedPorts, port)
	m.mu.Unlock()
}

// StartWorktree stops any prior services for the worktree, then launches all configured services
// in topological dependency order inside a single Win32 Job Object / POSIX group set, waiting for readiness.
// A lost port race restarts the whole stack once: every service was told its siblings' ports.
func (m *Manager) StartWorktree(ctx context.Context, opts StartOptions) ([]ServiceStatus, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	order, err := opts.Config.ServiceOrder()
	if err != nil {
		return nil, err
	}
	if err := m.StopWorktree(opts.WorktreeKey); err != nil {
		return nil, err
	}
	if len(order) == 0 {
		return []ServiceStatus{}, nil
	}

	statuses, retry, err := m.startStack(ctx, opts, order)
	if retry {
		statuses, _, err = m.startStack(ctx, opts, order)
	}
	return statuses, err
}

// startStack makes one launch of every service, and says whether a failed one
// is worth another on new ports.
func (m *Manager) startStack(ctx context.Context, opts StartOptions, order []string) ([]ServiceStatus, bool, error) {
	// Every port is chosen before the first launch, so that each service can be
	// told where all the others will listen.
	ports := make(map[string]int, len(order))
	releaseAll := func() {
		for _, p := range ports {
			m.releasePort(p)
		}
	}
	for _, name := range order {
		port, err := m.allocateEphemeralPort()
		if err != nil {
			releaseAll()
			return nil, false, aperr.Wrap(err, "EPHEMERAL_PORT_FAILED", err.Error(), "retry arboveil up --json")
		}
		ports[name] = port
	}

	job, err := newWorktreeJob()
	if err != nil {
		releaseAll()
		return nil, false, aperr.Wrap(err, "SUPERVISOR_JOB_FAILED", "failed to create OS process job object", "arboveil doctor --json")
	}

	grp := &worktreeGroup{
		worktreeKey: opts.WorktreeKey,
		job:         job,
		services:    make(map[string]*runningService, len(order)),
	}

	m.mu.Lock()
	m.groups[opts.WorktreeKey] = grp
	m.mu.Unlock()

	origin := fmt.Sprintf("http://%s.%s.localhost:%d", opts.Slug, opts.Project, opts.ProxyPort)
	serviceOrigins := make(map[string]string, len(order))
	for _, name := range order {
		serviceOrigins[name] = fmt.Sprintf("http://%s.%s.%s.localhost:%d", name, opts.Slug, opts.Project, opts.ProxyPort)
	}

	// ServiceOrder guarantees that each dependency's depth is known before its consumers.
	depth := map[string]int{}
	var waves [][]string
	for _, name := range order {
		level := 0
		for _, dep := range opts.Config.Services[name].DependsOn {
			level = max(level, depth[dep]+1)
		}
		depth[name] = level
		if level == len(waves) {
			waves = append(waves, nil)
		}
		waves[level] = append(waves[level], name)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, wave := range waves {
		var wg sync.WaitGroup
		var first error
		var retryable bool
		var once sync.Once
		for _, name := range wave {
			wg.Go(func() {
				_, retry, err := m.launchAndProbe(ctx, grp, opts, name, opts.Config.Services[name], ports, origin, serviceOrigins)
				if err != nil {
					once.Do(func() { first, retryable = err, retry; cancel() })
				}
			})
		}
		wg.Wait()
		if first != nil {
			// A stop that failed outranks the launch failure: only it says that
			// something may still run.
			if err := m.StopWorktree(opts.WorktreeKey); err != nil {
				stop := aperr.From(err)
				return nil, false, aperr.Wrap(errors.Join(err, first), aperr.Code(stop.Code), stop.Reason+"; after "+aperr.From(first).Reason, stop.FixCommand)
			}
			// The stop released the ports of launched services. Releasing those
			// again could free one another worktree has since reserved.
			m.mu.Lock()
			for name, port := range ports {
				if grp.services[name] == nil {
					delete(m.reservedPorts, port)
				}
			}
			m.mu.Unlock()
			return nil, retryable, first
		}
	}
	m.Forget(opts.WorktreeKey)
	return m.ServiceStatuses(opts.WorktreeKey), false, nil
}

// Orphan identifies a service process recorded by an earlier daemon.
type Orphan struct {
	PID      int
	Identity string
}

// InternalURLPrefix begins the variable that says where a service listens.
const InternalURLPrefix = "ARBOVEIL_INTERNAL_URL_"

// InternalURL is the variable naming where a service listens on this machine.
// It gives an address: server-side clients may not resolve *.localhost.
func InternalURL(name string, port int) (key, value string) {
	return InternalURLPrefix + envName(name), fmt.Sprintf("http://127.0.0.1:%d", port)
}

func envName(service string) string {
	return strings.ToUpper(strings.ReplaceAll(service, "-", "_"))
}

// ServiceEnv is the environment one service runs with, over base. A port of
// zero assigns none, so PORT is what base or the service's own env gives.
// siblingPorts holds the port of each service to give an internal URL for.
func ServiceEnv(base map[string]string, svcCfg config.ServiceConfig, name, slug string, port int, origin string, serviceOrigins map[string]string, siblingPorts map[string]int) map[string]string {
	vars := make(map[string]string, len(base)+16)
	for k, v := range base {
		vars[k] = v
	}
	if port > 0 {
		vars["PORT"] = fmt.Sprintf("%d", port)
	}
	vars["ORIGIN"] = origin
	vars["WORKTREE_SLUG"] = slug
	vars["ARBOVEIL_SERVICE"] = name
	vars["ARBOVEIL_ORIGIN"] = origin
	vars["ARBOVEIL_SERVICE_ORIGIN"] = serviceOrigins[name]
	// Sorted so that names differing only in case or "-" and "_" resolve the same way each launch.
	// A browser sends the host of an Origin in lower case.
	allowed := []string{strings.ToLower(origin)}
	for _, sName := range slices.Sorted(maps.Keys(serviceOrigins)) {
		sOrig := serviceOrigins[sName]
		key := envName(sName)
		vars["SERVICE_ORIGIN_"+key] = sOrig
		vars["SERVICE_ORIGIN."+sName] = sOrig
		allowed = append(allowed, strings.ToLower(sOrig))
		if p := siblingPorts[sName]; p > 0 {
			k, v := InternalURL(sName, p)
			vars[k] = v
		}
	}
	vars["ARBOVEIL_ALLOWED_ORIGINS"] = strings.Join(allowed, ",")
	for k, v := range svcCfg.Env {
		vars[k] = envfile.Interpolate(v, vars, nil)
	}
	return vars
}

// CheckServiceShadow refuses a service's own shadow address: checked holds the only one that was
// verified, and Prisma empties what it names.
func CheckServiceShadow(svcCfg config.ServiceConfig, name string, vars, checked map[string]string) error {
	for k := range svcCfg.Env {
		if strings.EqualFold(k, "SHADOW_DATABASE_URL") && vars[k] != checked["SHADOW_DATABASE_URL"] {
			return aperr.New("SHADOW_DB_UNVERIFIED",
				fmt.Sprintf("service %s sets %s, which arboveil cannot check", name, k),
				"remove it from the service's env in arboveil.toml")
		}
	}
	return nil
}

func ServiceDir(root string, svcCfg config.ServiceConfig) string {
	switch {
	case svcCfg.Cwd == "":
		return root
	case filepath.IsAbs(svcCfg.Cwd):
		return svcCfg.Cwd
	}
	return filepath.Join(root, filepath.FromSlash(svcCfg.Cwd))
}

func (m *Manager) launchAndProbe(
	ctx context.Context,
	grp *worktreeGroup,
	opts StartOptions,
	name string,
	svcCfg config.ServiceConfig,
	ports map[string]int,
	origin string,
	serviceOrigins map[string]string,
) (ServiceStatus, bool, error) {
	port := ports[name]
	vars := ServiceEnv(opts.BaseEnv, svcCfg, name, opts.Slug, port, origin, serviceOrigins, ports)
	mode := opts.Config.Database.Mode
	database := mode != "" && mode != "none"
	if database && !opts.Main {
		if err := CheckServiceShadow(svcCfg, name, vars, opts.BaseEnv); err != nil {
			return ServiceStatus{}, false, err
		}
	}
	expandedCmd := envfile.Interpolate(svcCfg.Cmd, vars, nil)
	expandedReady := envfile.Interpolate(svcCfg.Ready, vars, nil)
	workDir := ServiceDir(opts.WorktreePath, svcCfg)

	// Build child environment: inherit current OS env, then overlay worktree .env + service vars.
	envMap := make(map[string]string)
	// The daemon's database variables came from whichever shell started it, so a service of a project
	// with a database gets only what this worktree's settings give it.
	var private []string
	if database {
		private = slices.Concat(envfile.DatabaseKeys, envfile.DatabaseSecretKeys, []string{opts.Config.Database.EnvKey, "DB_DATABASE"})
	}
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 && !slices.ContainsFunc(private, func(k string) bool { return strings.EqualFold(k, kv[:idx]) }) {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	for k, v := range vars {
		envMap[k] = v
	}
	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}

	// For Laravel/Vite HMR fixtures, isolate public/hot to the worktree's *.localhost HMR origin.
	// With several HMR services only the alphabetically first writes it, matching the proxy's
	// unqualified HMR route, so the file never depends on launch order.
	if svcCfg.HMR && name == primaryHMRService(opts.Config) {
		hotDir := filepath.Join(opts.WorktreePath, "public")
		if _, err := os.Stat(hotDir); err == nil {
			_ = os.WriteFile(filepath.Join(hotDir, "hot"), []byte(serviceOrigins[name]+"\n"), 0o644)
		}
	}

	proc, err := startManagedProcess(grp.job, expandedCmd, workDir, envSlice)
	if err != nil {
		return ServiceStatus{}, false, aperr.Wrap(err, "SERVICE_SPAWN_FAILED",
			fmt.Sprintf("failed to spawn service %q: %v", name, err),
			fmt.Sprintf("check [services.%s].cmd in arboveil.toml", name))
	}

	ring := &logRing{added: func() { m.changed.Notify(opts.WorktreeKey) }}
	rs := &runningService{
		name:      name,
		cfg:       svcCfg,
		proc:      proc,
		port:      port,
		origin:    serviceOrigins[name],
		readyURL:  expandedReady,
		startedAt: time.Now().UTC(),
		logs:      ring,
	}

	go pumpStream(proc.Stdout(), ring, name, "stdout", m.masker)
	go pumpStream(proc.Stderr(), ring, name, "stderr", m.masker)

	m.mu.Lock()
	grp.services[name] = rs
	m.mu.Unlock()

	if err := waitReady(ctx, proc, ring, expandedReady, opts.Timeout); err != nil {
		tailLines := ring.tail(25, false)
		var tailText []string
		for _, l := range tailLines {
			tailText = append(tailText, fmt.Sprintf("[%s] %s", l.Stream, l.Line))
		}
		joined := strings.Join(tailText, "\n")
		lowerJoined := strings.ToLower(joined)
		retryable := strings.Contains(lowerJoined, "eaddrinuse") ||
			strings.Contains(lowerJoined, "address already in use") ||
			strings.Contains(lowerJoined, "only one usage of each socket address")

		return ServiceStatus{}, retryable, aperr.Wrap(err, "SERVICE_NOT_READY",
			fmt.Sprintf("service %q failed readiness probe (%s): %v", name, expandedReady, err),
			fmt.Sprintf("arboveil logs %s --json", name)).WithDetails(map[string]any{
			"service":   name,
			"probe":     expandedReady,
			"log_tail":  tailText,
			"exit_code": processExitCode(proc),
		})
	}

	return ServiceStatus{
		Name:      name,
		PID:       proc.PID(),
		Port:      port,
		Route:     svcCfg.Route,
		HMR:       svcCfg.HMR,
		Origin:    serviceOrigins[name],
		ReadyURL:  expandedReady,
		Status:    "running",
		Identity:  proc.Identity(),
		StartedAt: rs.startedAt.Format(time.RFC3339Nano),
	}, false, nil
}

func pumpStream(r io.ReadCloser, ring *logRing, svcName, stream string, masker *redact.Masker) {
	if r == nil {
		return
	}
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := masker.Scrub(sc.Text())
		ring.append(LogLine{
			Timestamp: time.Now().UTC(),
			Stream:    stream,
			Service:   svcName,
			Line:      line,
		})
	}
}

func waitReady(ctx context.Context, proc *managedProcess, ring *logRing, probe string, timeout time.Duration) error {
	if strings.TrimSpace(probe) == "" {
		// Brief crash check when no explicit probe is declared.
		select {
		case <-proc.Done():
			return fmt.Errorf("process exited immediately with code %d", proc.ExitCode())
		case <-time.After(150 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var regexMatcher *regexp.Regexp
	if strings.HasPrefix(probe, "regex:") {
		var err error
		regexMatcher, err = regexp.Compile(strings.TrimPrefix(probe, "regex:"))
		if err != nil {
			return fmt.Errorf("invalid readiness regex: %w", err)
		}
	}

	client := &http.Client{Timeout: 1500 * time.Millisecond}
	delay := 5 * time.Millisecond
	ticker := time.NewTimer(delay)
	defer ticker.Stop()

	for {
		select {
		case <-proc.Done():
			// Wait a short beat for stderr pipe goroutine to finish draining final crash lines.
			time.Sleep(50 * time.Millisecond)
			return fmt.Errorf("process exited early with exit code %d", proc.ExitCode())
		case <-probeCtx.Done():
			return fmt.Errorf("timed out after %s waiting for readiness probe %q", timeout, probe)
		case <-ticker.C:
			delay = min(delay*2, 40*time.Millisecond)
			ticker.Reset(delay)
			switch {
			case strings.HasPrefix(probe, "http://") || strings.HasPrefix(probe, "https://"):
				req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probe, nil)
				if err != nil {
					return err
				}
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 500 {
						return nil
					}
				}
			case strings.HasPrefix(probe, "tcp://"):
				addr := strings.TrimPrefix(probe, "tcp://")
				conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
				if err == nil {
					_ = conn.Close()
					return nil
				}
			case regexMatcher != nil:
				if ring.matchesRegex(regexMatcher) {
					return nil
				}
			default:
				return fmt.Errorf("unsupported probe scheme %q (use http://, tcp://, or regex:)", probe)
			}
		}
	}
}

// StopWorktree terminates the OS Job Object / process group for a worktree and releases its ports.
func (m *Manager) StopWorktree(worktreeKey string) error {
	m.mu.Lock()
	grp, ok := m.groups[worktreeKey]
	m.mu.Unlock()

	if !ok || grp == nil {
		return nil
	}
	if err := grp.job.Terminate(); err != nil {
		// A safety stop whoever asked: what still runs may hold the worktree's
		// database and ports.
		return aperr.Wrap(err, "SERVICE_STOP_FAILED",
			fmt.Sprintf("failed to stop services for worktree %s: %v", worktreeKey, err),
			"arboveil doctor --json && arboveil down --json")
	}

	m.mu.Lock()
	if m.groups[worktreeKey] == grp {
		delete(m.groups, worktreeKey)
		for name, rs := range grp.services {
			delete(m.reservedPorts, rs.port)
			rs.logs.retire()
			if m.past[worktreeKey] == nil {
				m.past[worktreeKey] = make(map[string]*logRing)
			}
			m.past[worktreeKey][name] = rs.logs
		}
	}
	m.mu.Unlock()
	return nil
}

// StopAll terminates every supervised worktree job object cleanly (used on daemon shutdown).
func (m *Manager) StopAll() {
	m.mu.Lock()
	keys := make([]string, 0, len(m.groups))
	for k := range m.groups {
		keys = append(keys, k)
	}
	m.mu.Unlock()
	for _, k := range keys {
		_ = m.StopWorktree(k)
	}
}

// ServiceStatuses returns current live statuses for a worktree's services.
func (m *Manager) ServiceStatuses(worktreeKey string) []ServiceStatus {
	m.mu.Lock()
	grp, ok := m.groups[worktreeKey]
	if !ok || grp == nil {
		m.mu.Unlock()
		return []ServiceStatus{}
	}
	snapshot := make([]*runningService, 0, len(grp.services))
	for _, rs := range grp.services {
		snapshot = append(snapshot, rs)
	}
	m.mu.Unlock()

	sort.Slice(snapshot, func(i, j int) bool {
		return snapshot[i].name < snapshot[j].name
	})

	out := make([]ServiceStatus, 0, len(snapshot))
	for _, rs := range snapshot {
		st := "running"
		exitCode := 0
		select {
		case <-rs.proc.Done():
			st = "exited"
			exitCode = rs.proc.ExitCode()
		default:
		}
		out = append(out, ServiceStatus{
			Name:      rs.name,
			PID:       rs.proc.PID(),
			Port:      rs.port,
			Route:     rs.cfg.Route,
			HMR:       rs.cfg.HMR,
			Origin:    rs.origin,
			ReadyURL:  rs.readyURL,
			Identity:  rs.proc.Identity(),
			Status:    st,
			ExitCode:  exitCode,
			StartedAt: rs.startedAt.Format(time.RFC3339Nano),
		})
	}
	return out
}

// Logs returns tail log lines for one service (or all services when service == ""),
// from the running stack and from what is kept of ended sessions. A tail of zero
// returns every line held.
func (m *Manager) Logs(worktreeKey, service string, tail int, stderrOnly bool) []LogLine {
	type source struct {
		ring *logRing
		proc *managedProcess // nil once stopped
	}
	sources := map[string]source{}
	m.mu.Lock()
	for name, ring := range m.past[worktreeKey] {
		sources[name] = source{ring: ring}
	}
	if grp := m.groups[worktreeKey]; grp != nil {
		for name, rs := range grp.services {
			sources[name] = source{ring: rs.logs, proc: rs.proc}
		}
	}
	m.mu.Unlock()

	all := []LogLine{}
	for name, s := range sources {
		if service != "" && name != service {
			continue
		}
		lines := s.ring.tail(tail, stderrOnly)
		if s.proc == nil || hasExited(s.proc) {
			for i := range lines {
				lines[i].Exited = true
			}
		}
		all = append(all, lines...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].Timestamp.Before(all[j].Timestamp)
	})
	if tail > 0 && len(all) > tail {
		all = all[len(all)-tail:]
	}
	return all
}

// StderrWindow implements proxy.StderrProvider for Flight Recorder 5xx correlation.
func (m *Manager) StderrWindow(worktreeKey, service string, from, to time.Time) []string {
	m.mu.Lock()
	ring := m.past[worktreeKey][service]
	if grp := m.groups[worktreeKey]; grp != nil && grp.services[service] != nil {
		ring = grp.services[service].logs
	}
	m.mu.Unlock()
	if ring == nil {
		return nil
	}
	return ring.stderrWindow(from, to)
}

// RunningWorktreeCount returns how many worktrees currently have supervised process groups.
func (m *Manager) RunningWorktreeCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, g := range m.groups {
		for _, s := range g.services {
			select {
			case <-s.proc.Done():
				continue
			default:
				n++
			}
			break
		}
	}
	return n
}

func hasExited(proc *managedProcess) bool {
	select {
	case <-proc.Done():
		return true
	default:
		return false
	}
}

func processExitCode(proc *managedProcess) int {
	select {
	case <-proc.Done():
		return proc.ExitCode()
	default:
		return -1
	}
}

// RunBackground owns the entire migration tree. Killing only the shell can
// leave its child writing to a standby after the daemon retires that database.
func RunBackground(ctx context.Context, command, dir string, env []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	job, err := newWorktreeJob()
	if err != nil {
		return err
	}
	proc, err := startManagedProcess(job, command, dir, env)
	if err != nil {
		_ = job.Terminate()
		return err
	}
	for _, pipe := range []io.ReadCloser{proc.Stdout(), proc.Stderr()} {
		go func() { defer pipe.Close(); _, _ = io.Copy(io.Discard, pipe) }()
	}
	select {
	case <-ctx.Done():
		if err := stopBackground(job, proc); err != nil {
			return errors.Join(ctx.Err(), err)
		}
		return ctx.Err()
	case <-proc.Done():
		var failed error
		if code := proc.ExitCode(); code != 0 {
			failed = fmt.Errorf("standby migration exited with status %d", code)
		}
		return errors.Join(failed, stopBackground(job, proc))
	}
}

// StillRunning is a migration whose tree could not be stopped. What it uses
// must not be removed until Stop succeeds.
type StillRunning struct {
	job    *WorktreeJob
	exited <-chan struct{}
	err    error
}

func (e *StillRunning) Error() string {
	return "standby migration may still be running: " + e.err.Error()
}

func (e *StillRunning) Unwrap() error { return e.err }

func (e *StillRunning) Stop() error {
	if err := e.job.Terminate(); err != nil {
		return err
	}
	// A job closed by an earlier try succeeds without showing anything exited.
	select {
	case <-e.exited:
		return nil
	case <-time.After(time.Second):
		return errors.New("its shell did not exit")
	}
}

// stopBackground ends a migration's tree, saying if some of it may still run.
// It does not wait without limit: a stop that failed may have signalled nothing.
func stopBackground(job *WorktreeJob, proc *managedProcess) error {
	err := job.Terminate()
	if err != nil {
		err = job.Terminate()
	}
	if err != nil {
		_ = proc.Kill()
	}
	select {
	case <-proc.Done():
	case <-time.After(5 * time.Second):
		err = errors.Join(err, errors.New("its shell did not exit"))
	}
	if err != nil {
		return &StillRunning{job, proc.Done(), err}
	}
	return nil
}

// primaryHMRService returns the alphabetically first HMR-enabled service, or "" when none.
func primaryHMRService(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	primary := ""
	for name, svc := range cfg.Services {
		if svc.HMR && (primary == "" || name < primary) {
			primary = name
		}
	}
	return primary
}

// Memory reads the resident memory of each running worktree's process tree. It
// is asked for, never sampled.
func (m *Manager) Memory() map[string]uint64 {
	m.mu.Lock()
	jobs := make(map[string]*WorktreeJob, len(m.groups))
	for key, grp := range m.groups {
		jobs[key] = grp.job
	}
	m.mu.Unlock()
	return jobsMemory(jobs)
}
