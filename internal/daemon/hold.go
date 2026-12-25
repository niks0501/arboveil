package daemon

import (
	"bufio"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// pinRequest holds the database a hold's query names, if it names one, and
// answers the refusal when the worktree no longer leases it.
func (d *Daemon) pinRequest(w http.ResponseWriter, r *http.Request) (release func(), ok bool) {
	q := r.URL.Query()
	if !q.Has("worktree") {
		return func() {}, true
	}
	db, _ := strconv.Atoi(q.Get("db"))
	release, ok = d.pin(ExecLease{q.Get("worktree"), q.Get("branch"), q.Get("endpoint"), db})
	if !ok {
		http.Error(w, "the Redis lease changed", http.StatusConflict)
	}
	return release, ok
}

// handleExecGuard stays open while a command runs, and stops the command's tree
// if its caller goes without releasing it.
func (d *Daemon) handleExecGuard(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	// Before any answer: a refusal is sent while the caller's body stays open.
	if rc.EnableFullDuplex() != nil {
		return
	}
	// Released on return, after an abandoned tree has been stopped.
	release, ok := d.pinRequest(w, r)
	if !ok {
		return
	}
	defer release()
	if path := r.URL.Query().Get("mail"); path != "" {
		port, _ := strconv.Atoi(r.URL.Query().Get("mail_port"))
		done, ok := d.useMail(path, port)
		if !ok {
			http.Error(w, mailPortTaken, http.StatusConflict)
			return
		}
		defer done()
	}
	if rc.Flush() != nil {
		return
	}
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		for in := bufio.NewScanner(r.Body); in.Scan(); {
			lines <- slices.Clone(in.Bytes())
		}
	}()
	// The body may not be read once this returns.
	drain := func() {
		for range lines {
		}
	}
	var owned supervisor.Owned
	for {
		select {
		case <-d.stopping:
			_ = rc.SetReadDeadline(time.Now())
			drain()
			return
		case line, ok := <-lines:
			switch {
			case !ok:
				if err := owned.Stop(); err != nil {
					log.Printf("stop an abandoned command: %v", err)
				}
				return
			case string(line) == holdDone:
				drain()
				return
			case json.Unmarshal(line, &owned) == nil:
				if _, err := w.Write([]byte("ok\n")); err == nil {
					_ = rc.Flush()
				}
			}
		}
	}
}
