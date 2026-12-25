package onboarding

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/niks0501/arboveil/internal/redact"
)

// Intent: the polyglot onboarding ask - init must suggest a start command that
// uses the repository's own package manager and binds the leased port, so that
// parallel worktrees never fight over a framework's default port.
func TestInspectSuggestsStartCommandFromManifest(t *testing.T) {
	cases := []struct {
		name, lockfile, manifest string
		service, cmd             string
	}{
		{"next with pnpm", "pnpm-lock.yaml", `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15.1.0"}}`,
			"web", "pnpm run dev --hostname 127.0.0.1 --port ${PORT}"},
		{"astro with bun", "bun.lock", `{"scripts":{"dev":"astro dev"},"dependencies":{"astro":"5.1.0"}}`,
			"web", "bun run dev --host 127.0.0.1 --port ${PORT}"},
		{"nuxt with yarn", "yarn.lock", `{"scripts":{"dev":"nuxt dev"},"dependencies":{"nuxt":"3.15.0"}}`,
			"web", "yarn run dev --host 127.0.0.1 --port ${PORT}"},
		{"sveltekit with npm", "package-lock.json", `{"scripts":{"dev":"vite dev"},"devDependencies":{"@sveltejs/kit":"2.15.0","vite":"6.0.0"}}`,
			"web", "npm run dev -- --host 127.0.0.1 --port ${PORT} --strictPort"},
		{"remix on vite", "package-lock.json", `{"scripts":{"dev":"remix vite:dev"},"dependencies":{"@remix-run/react":"2.15.0"},"devDependencies":{"@remix-run/dev":"2.15.0","vite":"5.4.0"}}`,
			"web", "npm run dev -- --host 127.0.0.1 --port ${PORT} --strictPort"},
		{"hono on wrangler", "pnpm-lock.yaml", `{"scripts":{"dev":"wrangler dev src/index.ts"},"dependencies":{"hono":"4.6.0"}}`,
			"api", "pnpm run dev --ip 127.0.0.1 --port ${PORT}"},
		{"hono on node", "pnpm-lock.yaml", `{"scripts":{"dev":"tsx watch src/index.ts"},"dependencies":{"hono":"4.6.0"}}`,
			"api", "pnpm run dev"},
		{"vite only", "pnpm-lock.yaml", `{"scripts":{"dev":"vite"},"devDependencies":{"vite":"6.0.0"}}`,
			"vite", "pnpm run dev --host 127.0.0.1 --port ${PORT} --strictPort"},
		{"packageManager field", "", `{"packageManager":"pnpm@9.15.0","scripts":{"start":"node server.js"}}`,
			"app", "pnpm run start"},
		{"start script only", "package-lock.json", `{"scripts":{"start":"node server.js"}}`,
			"app", "npm start"},
		{"library without dev or start", "package-lock.json", `{"scripts":{"build":"tsc","test":"vitest"},"devDependencies":{"vite":"6.0.0"}}`,
			"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			mustWrite(t, filepath.Join(repo, "package.json"), tc.manifest)
			if tc.lockfile != "" {
				mustWrite(t, filepath.Join(repo, tc.lockfile), "")
			}
			report, err := Inspect(repo, redact.NewMasker())
			if err != nil {
				t.Fatal(err)
			}
			if tc.service == "" {
				if len(report.SuggestedServices) != 0 {
					t.Fatalf("expected no service, got %+v", report.SuggestedServices)
				}
				return
			}
			if len(report.SuggestedServices) != 1 || report.SuggestedServices[tc.service].Cmd != tc.cmd {
				t.Fatalf("expected only %s = %q, got %+v", tc.service, tc.cmd, report.SuggestedServices)
			}
		})
	}
}

// Intent: the polyglot onboarding ask - a Turborepo workspace gets one service
// per package, run by the workspace's manager, and no root script that would
// start every package on the same port.
func TestInspectTurborepoWorkspace(t *testing.T) {
	repo := t.TempDir()
	mustWrite(t, filepath.Join(repo, "package.json"), `{"scripts":{"dev":"turbo run dev"},"devDependencies":{"turbo":"2.3.0"}}`)
	mustWrite(t, filepath.Join(repo, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n")
	mustWrite(t, filepath.Join(repo, "apps", "web", "package.json"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15.1.0"}}`)

	report, err := Inspect(repo, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(report.Stacks, "turborepo") {
		t.Fatalf("expected turborepo stack, got %v", report.Stacks)
	}
	web := report.SuggestedServices["apps-web-web"]
	if len(report.SuggestedServices) != 1 || web.Cmd != "pnpm run dev --hostname 127.0.0.1 --port ${PORT}" || web.Cwd != "apps/web" {
		t.Fatalf("expected only the apps/web service, got %+v", report.SuggestedServices)
	}
}

// Intent: the polyglot onboarding ask - Python, Rust, Go and Ruby projects are
// recognised, a uv project isolates .venv, and local env files are picked up in
// the order frameworks load them.
func TestInitPolyglotRepository(t *testing.T) {
	repo := t.TempDir()
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[project]\nname = \"shop\"\ndependencies = [\n  \"django>=5.1\",\n]\n")
	mustWrite(t, filepath.Join(repo, "uv.lock"), "version = 1\n")
	mustWrite(t, filepath.Join(repo, "manage.py"), "#!/usr/bin/env python\n")
	mustWrite(t, filepath.Join(repo, "crates", "worker", "Cargo.toml"), "[package]\nname = \"worker\"\n")
	mustWrite(t, filepath.Join(repo, "tools", "go.mod"), "module example.com/tools\n\ngo 1.25\n")
	mustWrite(t, filepath.Join(repo, "admin", "Gemfile"), "source \"https://rubygems.org\"\ngem \"rails\", \"~> 8.0\"\n")
	mustWrite(t, filepath.Join(repo, ".env"), "DATABASE_URL=postgres://app@localhost:5432/shop\n")
	mustWrite(t, filepath.Join(repo, ".env.local"), "DEBUG=true\n")
	mustWrite(t, filepath.Join(repo, ".env.development.local"), "LOG_LEVEL=debug\n")

	report, err := Inspect(repo, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	wantStacks := []string{"django", "go", "python", "rails", "ruby", "rust"}
	if !slices.Equal(report.Stacks, wantStacks) {
		t.Fatalf("stacks = %v, want %v", report.Stacks, wantStacks)
	}
	if want := []string{".venv"}; !slices.Equal(report.DepPaths, want) {
		t.Fatalf("dep_paths = %v, want %v", report.DepPaths, want)
	}
	api := report.SuggestedServices["api"].Cmd
	rails := report.SuggestedServices["admin-web"]
	if api != "uv run python manage.py runserver 127.0.0.1:${PORT}" ||
		rails.Cmd != "bundle exec rails server -b 127.0.0.1 -p ${PORT}" || rails.Cwd != "admin" {
		t.Fatalf("unexpected services: %+v", report.SuggestedServices)
	}

	cfg, _, _, err := Init(repo, nil, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".env.development.local", ".env.local", ".env"}; !slices.Equal(cfg.Env.Files, want) {
		t.Fatalf("env.files = %v, want %v", cfg.Env.Files, want)
	}
	if cfg.Database.EnvKey != "DATABASE_URL" {
		t.Fatalf("database.env_key = %q, want DATABASE_URL", cfg.Database.EnvKey)
	}
}

// Intent: the polyglot onboarding ask - DATABASE_URL is chosen only when
// DB_DATABASE is absent.
func TestInitKeepsDBDatabaseWhenPresent(t *testing.T) {
	repo := t.TempDir()
	mustWrite(t, filepath.Join(repo, ".env"), "DB_CONNECTION=mysql\nDB_DATABASE=shop\nDATABASE_URL=mysql://app@localhost:3306/shop\n")
	cfg, _, _, err := Init(repo, nil, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.EnvKey != "DB_DATABASE" {
		t.Fatalf("database.env_key = %q, want DB_DATABASE", cfg.Database.EnvKey)
	}
}

// Intent: the multi-harness ask - Cursor and OpenCode read the shared
// .agents/skills guide, so naming either installs it.
func TestCursorAndOpenCodeUseSharedGuide(t *testing.T) {
	for _, host := range []string{"cursor", "opencode"} {
		t.Run(host, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			if _, err := ManageSkill(home, "install", host, false); err != nil {
				t.Fatal(err)
			}
			if !fileExists(filepath.Join(home, ".agents", "skills", "arboveil", "SKILL.md")) {
				t.Fatal("skill install wrote no shared guide")
			}
			if _, err := Integrate(repo, []string{host}); err != nil {
				t.Fatal(err)
			}
			if !fileExists(filepath.Join(repo, ".agents", "skills", "arboveil", "SKILL.md")) {
				t.Fatal("integrate wrote no shared guide")
			}
		})
	}
}
