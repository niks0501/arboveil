package onboarding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
)

type packageJSON struct {
	PackageManager  string            `json:"packageManager"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func (p packageJSON) has(name string) bool {
	_, a := p.Dependencies[name]
	_, b := p.DevDependencies[name]
	return a || b
}

// packageManager follows the nearest lockfile, since a workspace keeps one at
// its root, then the packageManager field, then npm.
func packageManager(repoRoot, dirFull string, pkg packageJSON) string {
	for dir := dirFull; ; dir = filepath.Dir(dir) {
		for _, lock := range []string{"pnpm-lock.yaml", "bun.lock", "bun.lockb", "yarn.lock", "package-lock.json"} {
			if fileExists(filepath.Join(dir, lock)) {
				return lockfileManagers[lock]
			}
		}
		if rel, err := filepath.Rel(repoRoot, dir); err != nil || rel == "." || !filepath.IsLocal(rel) {
			break
		}
	}
	name, _, _ := strings.Cut(pkg.PackageManager, "@")
	switch name {
	case "pnpm", "yarn", "bun":
		return name
	}
	return "npm"
}

// runScript builds a package script command. Only npm needs `--` before the
// script's own flags; pnpm would pass it through to the program.
func runScript(pm, script, flags string) string {
	cmd := pm + " run " + script
	if pm == "npm" && script == "start" {
		cmd = "npm start"
	}
	if flags == "" {
		return cmd
	}
	if pm == "npm" {
		return cmd + " -- " + flags
	}
	return cmd + " " + flags
}

func inspectPackageJSON(report *InspectReport, stackSet, pmSet map[string]bool, relDir string, data []byte) {
	var pkg packageJSON
	// A file that does not parse still marks a Node package.
	_ = json.Unmarshal(data, &pkg)
	dirFull := report.RepoRoot
	if relDir != "." {
		dirFull = filepath.Join(report.RepoRoot, filepath.FromSlash(relDir))
	}
	pm := packageManager(report.RepoRoot, dirFull, pkg)
	pmSet[pm] = true

	if pkg.has("turbo") || fileExists(filepath.Join(dirFull, "turbo.json")) {
		stackSet["turborepo"] = true
	}
	script := "dev"
	if _, dev := pkg.Scripts["dev"]; !dev && len(pkg.Scripts) > 0 {
		script = ""
		if _, start := pkg.Scripts["start"]; start {
			script = "start"
		}
	}
	viteConfig := slices.ContainsFunc([]string{"vite.config.ts", "vite.config.js", "vite.config.mjs", "vite.config.mts"}, func(name string) bool {
		return fileExists(filepath.Join(dirFull, name))
	})
	add := func(base, flags, ready, route string, hmr bool) {
		if script == "" {
			return
		}
		svc := config.ServiceConfig{Cmd: runScript(pm, script, flags), Ready: ready, Route: route, HMR: hmr}
		if relDir != "." {
			svc.Cwd = relDir
		}
		report.SuggestedServices[scopedServiceName(base, relDir)] = svc
	}
	const (
		httpReady = "http://127.0.0.1:${PORT}"
		tcpReady  = "tcp://127.0.0.1:${PORT}"
		hostPort  = "--host 127.0.0.1 --port ${PORT}"
		viteFlags = hostPort + " --strictPort"
	)
	switch {
	case pkg.has("next"):
		stackSet["nextjs"] = true
		add("web", "--hostname 127.0.0.1 --port ${PORT}", httpReady, "/", false)
	case pkg.has("nuxt"):
		stackSet["nuxt"] = true
		add("web", hostPort, tcpReady, "/", false)
	case pkg.has("astro"):
		stackSet["astro"] = true
		add("web", hostPort, tcpReady, "/", false)
	case pkg.has("@sveltejs/kit"):
		stackSet["sveltekit"] = true
		add("web", viteFlags, tcpReady, "/", false)
	case pkg.has("@remix-run/dev") || pkg.has("@remix-run/react"):
		stackSet["remix"] = true
		// The classic compiler reads PORT; its --port is for another socket.
		flags := ""
		if pkg.has("vite") || viteConfig {
			flags = viteFlags
		}
		add("web", flags, tcpReady, "/", false)
	case pkg.has("hono"):
		stackSet["hono"] = true
		flags := ""
		if strings.HasPrefix(pkg.Scripts[script], "wrangler ") {
			flags = "--ip 127.0.0.1 --port ${PORT}"
		}
		add("api", flags, tcpReady, "/", false)
	case pkg.has("vite") || viteConfig:
		stackSet["vite"] = true
		add("vite", viteFlags, tcpReady, "", true)
	case relDir == "." && !stackSet["turborepo"] && !stackSet["laravel"]:
		// A Turborepo root script starts every package, which would ignore PORT.
		if _, start := pkg.Scripts["start"]; start || len(pkg.Scripts) == 0 {
			script = "start"
		}
		_, hasAPI := report.SuggestedServices["api"]
		_, hasWeb := report.SuggestedServices["web"]
		if !hasAPI && !hasWeb {
			add("app", "", httpReady+"/health", "/", false)
		}
	}
}

var (
	djangoRe = regexp.MustCompile(`(?im)^\s*"?django\b`)
	railsRe  = regexp.MustCompile(`(?m)^\s*gem\s+['"]rails['"]`)
)

// inspectManifest records stacks named by project files other than package.json.
func inspectManifest(report *InspectReport, stackSet, pmSet, depSet map[string]bool, relDir, name, path string) {
	dir := filepath.Dir(path)
	service := func(base, cmd string) {
		svc := config.ServiceConfig{Cmd: cmd, Ready: "tcp://127.0.0.1:${PORT}", Route: "/"}
		if relDir != "." {
			svc.Cwd = relDir
		}
		report.SuggestedServices[scopedServiceName(base, relDir)] = svc
	}
	switch name {
	case "pyproject.toml", "manage.py":
		stackSet["python"] = true
		uv := fileExists(filepath.Join(dir, "uv.lock"))
		if uv {
			depSet[relJoin(relDir, ".venv")] = true
		}
		if name == "pyproject.toml" {
			b, _ := os.ReadFile(path)
			if djangoRe.Match(b) {
				stackSet["django"] = true
			}
			return
		}
		stackSet["django"] = true
		python := "python"
		// A workspace member has no lockfile of its own.
		if uv || fileExists(filepath.Join(report.RepoRoot, "uv.lock")) {
			python = "uv run python"
		}
		service("api", python+" manage.py runserver 127.0.0.1:${PORT}")
	case "Cargo.toml":
		stackSet["rust"] = true
		pmSet["cargo"] = true
	case "go.mod":
		stackSet["go"] = true
		pmSet["go"] = true
	case "Gemfile":
		stackSet["ruby"] = true
		pmSet["bundler"] = true
		b, _ := os.ReadFile(path)
		if !railsRe.Match(b) {
			return
		}
		stackSet["rails"] = true
		service("web", "bundle exec rails server -b 127.0.0.1 -p ${PORT}")
	}
}

// isEnvName reports the env files arboveil isolates or takes examples from.
func isEnvName(name string) bool {
	if name == ".env" || name == ".env.example" || name == ".env.local" {
		return true
	}
	return strings.HasPrefix(name, ".env.") && strings.HasSuffix(name, ".local")
}

// envRank orders the env files of one directory the way frameworks load them,
// because the first file wins the merge.
func envRank(path string) int {
	name := path[strings.LastIndexByte(path, '/')+1:]
	switch {
	case name == ".env":
		return 2
	case name == ".env.local":
		return 1
	case strings.HasPrefix(name, ".env.") && strings.HasSuffix(name, ".local"):
		return 0
	}
	return 3
}
