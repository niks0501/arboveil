package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/onboarding"
)

func (r *Runner) cmdInspect(args []string) error {
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	rep, err := onboarding.Inspect(wt.MainRepoPath, r.Masker)
	if err != nil {
		return err
	}
	startup := onboarding.StartupStatus(wt, r.HomeDir)
	if r.JSONOut {
		payload := map[string]any{
			"ok":                 true,
			"project":            rep.Project,
			"repo_root":          rep.RepoRoot,
			"has_config":         rep.HasConfig,
			"stacks":             rep.Stacks,
			"package_managers":   rep.PackageManagers,
			"lockfiles":          rep.Lockfiles,
			"dep_paths":          rep.DepPaths,
			"env_files":          rep.EnvFiles,
			"live_key_warnings":  rep.LiveKeyWarnings,
			"detected_harnesses": rep.DetectedHarnesses,
			"startup_hooks":      startup,
			"startup_worktree":   wt.WorktreePath,
			"skill_states":       rep.SkillStates,
			"suggested_database": rep.SuggestedDatabase,
			"suggested_services": rep.SuggestedServices,
			"questions":          rep.Questions,
		}
		if rep.Compose != nil {
			payload["compose"] = rep.Compose
		}
		r.emitJSON(payload)
		return nil
	}
	fmt.Fprintf(r.Stdout, "Project: %s (%s)\n", rep.Project, rep.RepoRoot)
	fmt.Fprintf(r.Stdout, "Stacks:  %s\n", strings.Join(rep.Stacks, ", "))
	fmt.Fprintf(r.Stdout, "DB mode: %s\n", rep.SuggestedDatabase)
	fmt.Fprintf(r.Stdout, "Main checkout skills: %v\n", rep.SkillStates)
	fmt.Fprintf(r.Stdout, "Startup hooks for %s (host trust and loading unknown):\n", wt.WorktreePath)
	for _, h := range startup {
		fmt.Fprintf(r.Stdout, "%s (%s %s): %s, local approval=%t. %s\n", h.Host, h.Scope, h.Path, h.State, h.Approved, h.Trust)
	}
	if len(rep.LiveKeyWarnings) > 0 {
		fmt.Fprintf(r.Stdout, "Live-key warnings: %d\n", len(rep.LiveKeyWarnings))
	}
	if rep.Compose != nil {
		for _, w := range rep.Compose.Warnings {
			fmt.Fprintf(r.Stdout, "%s %s: %s\n", rep.Compose.File, w.Target, w.Message)
		}
	}
	return nil
}

func (r *Runner) cmdInit(args []string) error {
	var fromJSON string
	var useDefaults bool
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--from-json":
			if i+1 >= len(args) {
				return aperr.New("INVALID_FLAG", "--from-json requires a file path or '-'", "arboveil init --from-json answers.json --json")
			}
			i++
			fromJSON = args[i]
		case strings.HasPrefix(args[i], "--from-json="):
			fromJSON = strings.TrimPrefix(args[i], "--from-json=")
		case args[i] == "--defaults":
			useDefaults = true
		}
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}

	var spec *onboarding.InitSpec
	if fromJSON != "" {
		var raw []byte
		if fromJSON == "-" {
			raw, err = io.ReadAll(r.Stdin)
		} else {
			path := fromJSON
			if !filepath.IsAbs(path) {
				path = filepath.Join(r.Cwd, path)
			}
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return aperr.Wrap(err, "INIT_JSON_READ_FAILED", fmt.Sprintf("failed to read --from-json source: %v", err), "arboveil init --defaults --json")
		}
		spec, err = onboarding.ParseInitJSON(raw)
		if err != nil {
			return err
		}
	} else if !useDefaults {
		if !r.IsTTY || r.JSONOut {
			return aperr.New("NON_INTERACTIVE_INIT",
				"interactive init cannot prompt in non-TTY or --json mode",
				"arboveil inspect --json && arboveil init --from-json answers.json --json (or --defaults)")
		}
		// Interactive 3-question terminal prompt for humans.
		inspected, ierr := onboarding.Inspect(wt.MainRepoPath, r.Masker)
		if ierr != nil {
			return ierr
		}
		spec = &onboarding.InitSpec{}
		reader := bufio.NewReader(r.Stdin)
		for _, q := range inspected.Questions {
			fmt.Fprintf(r.Stderr, "%s [%s] (default: %s): ", q.Prompt, strings.Join(q.Options, "/"), q.Recommended)
			line, _ := reader.ReadString('\n')
			ans := strings.TrimSpace(line)
			if ans == "" {
				ans = q.Recommended
			}
			switch q.ID {
			case "database_mode":
				spec.DatabaseMode = ans
			case "deps_strategy":
				spec.DepsStrategy = ans
			case "env_policy":
				spec.DefaultPolicy = ans
			}
		}
	}

	cfg, cfgPath, giUpdated, err := onboarding.Init(wt.MainRepoPath, spec, r.Masker)
	if err != nil {
		return err
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":                true,
			"config_path":       cfgPath,
			"gitignore_updated": giUpdated,
			"config":            cfg,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Wrote %s\n", cfgPath)
	return nil
}

func (r *Runner) cmdIntegrate(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		r.printUsage()
		return nil
	}
	if len(args) > 0 {
		flag, value, inline := strings.Cut(args[0], "=")
		if flag == "--startup" || flag == "--remove-startup" {
			if !inline && len(args) == 2 {
				value = args[1]
			}
			if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") || inline && len(args) != 1 {
				return aperr.New("INVALID_FLAG", flag+" requires one comma-separated host list", "arboveil integrate --help")
			}
			return r.integrateStartup(flag, value)
		}
	}
	return r.integrateHarnesses(args)
}

func (r *Runner) integrateStartup(flag, value string) error {
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	action := "install"
	if flag == "--remove-startup" {
		action = "remove"
	}
	res, err := onboarding.ManageStartup(wt, r.HomeDir, action, value)
	if err != nil {
		return err
	}
	states := onboarding.StartupStatus(wt, r.HomeDir)
	if r.JSONOut {
		r.emitJSON(map[string]any{"ok": true, "harnesses": res.Harnesses, "files_written": res.FilesWritten, "startup_action": action, "startup_worktree": wt.WorktreePath, "startup_hooks": states})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Startup %s for %s: %s\n", action, wt.WorktreePath, strings.Join(res.Harnesses, ", "))
	for _, h := range states {
		fmt.Fprintf(r.Stdout, "%s (%s %s): %s, local approval=%t. %s\n", h.Host, h.Scope, h.Path, h.State, h.Approved, h.Trust)
	}
	return nil
}

func (r *Runner) integrateHarnesses(args []string) error {
	var harnesses []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--harnesses" && i+1 < len(args) {
			i++
			harnesses = append(harnesses, strings.Split(args[i], ",")...)
		} else if strings.HasPrefix(args[i], "--harnesses=") {
			harnesses = append(harnesses, strings.Split(strings.TrimPrefix(args[i], "--harnesses="), ",")...)
		} else {
			return aperr.New("INVALID_FLAG", "expected --harnesses with a target list", "arboveil help")
		}
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	res, err := onboarding.Integrate(wt.MainRepoPath, harnesses)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":            true,
			"harnesses":     res.Harnesses,
			"files_written": res.FilesWritten,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Integrated harnesses (%s): %s\n", strings.Join(res.Harnesses, ", "), strings.Join(res.FilesWritten, ", "))
	return nil
}
