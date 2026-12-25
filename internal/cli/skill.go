package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/onboarding"
)

const skillUsage = `arboveil skill install|status|update|uninstall --global [--dry-run] [--json]
  --targets codex,gemini,cursor,opencode,claude,antigravity (default: all; the first four share one file)
  --user-home <absolute directory> (default: OS user home; --home also scopes skill commands)`

func (r *Runner) cmdSkill(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(r.Stdout, skillUsage)
		return nil
	}
	op := args[0]
	switch op {
	case "install", "status", "update", "uninstall":
	default:
		return aperr.New("INVALID_FLAG", "unknown skill operation", skillUsage)
	}
	home := r.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	fs := flag.NewFlagSet("skill", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	global := fs.Bool("global", false, "")
	dry := fs.Bool("dry-run", false, "")
	var targets []string
	fs.Func("targets", "", func(value string) error {
		targets = append(targets, value)
		return nil
	})
	fs.StringVar(&home, "user-home", home, "")
	if err := fs.Parse(args[1:]); err == flag.ErrHelp {
		fmt.Fprintln(r.Stdout, skillUsage)
		return nil
	} else if err != nil || fs.NArg() != 0 || !*global {
		return aperr.New("INVALID_FLAG", "skill requires --global and valid flags", skillUsage)
	}
	if len(targets) == 0 {
		targets = []string{"all"}
	}
	report, err := onboarding.ManageSkill(home, op, strings.Join(targets, ","), *dry)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(report)
		return nil
	}
	if *dry {
		fmt.Fprintln(r.Stdout, "Dry run; no files changed.")
	}
	for _, item := range report.Copies {
		fmt.Fprintf(r.Stdout, "%s: %s -> %s (%s)\n", item.Path, item.State, item.Action, strings.Join(item.Visible, ", "))
	}
	if report.Shadow {
		fmt.Fprintln(r.Stdout, "Antigravity App and CLI prefer the native copy over the shared copy.")
	}
	return nil
}
