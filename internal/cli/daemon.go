package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
)

func (r *Runner) cmdDaemon(ctx context.Context, args []string) error {
	sub := ""
	foreground := false
	proxyPort := 0
	idleTimeout := 10 * time.Minute

	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "status" || args[i] == "stop" || args[i] == "start":
			sub = args[i]
		case args[i] == "--foreground":
			foreground = true
		case args[i] == "--proxy-port" && i+1 < len(args):
			i++
			if p, err := strconv.Atoi(args[i]); err == nil && p > 0 {
				proxyPort = p
			}
		case strings.HasPrefix(args[i], "--proxy-port="):
			if p, err := strconv.Atoi(strings.TrimPrefix(args[i], "--proxy-port=")); err == nil && p > 0 {
				proxyPort = p
			}
		case args[i] == "--idle-timeout" && i+1 < len(args):
			i++
			if d, err := time.ParseDuration(args[i]); err == nil {
				idleTimeout = d
			}
		}
	}

	switch sub {
	case "status":
		_, health, err := daemon.Connect(r.HomeDir)
		if err != nil {
			if r.JSONOut {
				r.emitJSON(map[string]any{"ok": true, "running": false})
			} else {
				fmt.Fprintln(r.Stdout, "Daemon is not running.")
			}
			return nil
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "running": true, "health": health})
		} else {
			fmt.Fprintf(r.Stdout, "Daemon running (pid %d, proxy :%d, active worktrees %d)\n", health.PID, health.ProxyPort, health.RunningWorktrees)
		}
		return nil
	case "stop":
		c, _, err := daemon.Connect(r.HomeDir)
		if err != nil {
			if r.JSONOut {
				r.emitJSON(map[string]any{"ok": true, "stopped": true, "note": "not running"})
			} else {
				fmt.Fprintln(r.Stdout, "Daemon is not running.")
			}
			return nil
		}
		if err := c.Shutdown(ctx); err != nil {
			return err
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "stopped": true})
		} else {
			fmt.Fprintln(r.Stdout, "Daemon stopped.")
		}
		return nil
	default:
		if proxyPort == 0 {
			p, e := config.MachinePort(r.HomeDir, config.DefaultProxyPort)
			if e != nil {
				return e
			}
			proxyPort = p
		}
		if !foreground {
			c, err := daemon.EnsureRunning(r.HomeDir, proxyPort)
			if err != nil {
				return err
			}
			if r.JSONOut {
				r.emitJSON(map[string]any{"ok": true, "running": true, "pid": c.Meta().PID, "proxy_port": c.Meta().ProxyPort})
			} else {
				fmt.Fprintf(r.Stdout, "Daemon running (pid %d, proxy :%d)\n", c.Meta().PID, c.Meta().ProxyPort)
			}
			return nil
		}
		d, err := daemon.Start(daemon.Options{
			HomeDir:     r.HomeDir,
			ProxyPort:   proxyPort,
			IdleTimeout: idleTimeout,
		})
		if err != nil {
			return err
		}
		r.logf("arboveil daemon started (pid=%d proxy=:%d control=%s)", d.Meta().PID, d.Meta().ProxyPort, d.Meta().ControlAddr)
		d.RunUntilSignal()
		return nil
	}
}
