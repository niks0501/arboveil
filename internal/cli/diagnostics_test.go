package cli_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/daemon"
	_ "modernc.org/sqlite"
)

type doctorCheckResult struct {
	Name, Status, Message string
}

type doctorJSONResult struct {
	OK     bool
	Checks []doctorCheckResult
}

func runDoctorJSON(t *testing.T, root, home string) (int, doctorJSONResult, string) {
	t.Helper()
	r := cli.NewRunner()
	r.Cwd = root
	r.HomeDir = home
	var buf bytes.Buffer
	r.Stdout = &buf
	code := r.Run([]string{"doctor", "--json"})
	var result doctorJSONResult
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatalf("doctor --json invalid JSON (exit %d): %v\n%s", code, err, buf.String())
	}
	return code, result, buf.String()
}

func findDoctorCheck(t *testing.T, checks []doctorCheckResult, name, raw string) doctorCheckResult {
	t.Helper()
	for _, check := range checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("missing %s check: %s", name, raw)
	return doctorCheckResult{}
}

// Agent diagnostics require one parseable failure document and a failing exit status.
func TestDoctorBrokenHook(t *testing.T) {
	root := t.TempDir()
	runGitClean(t, root, "init")
	mustWriteFile(t, filepath.Join(root, "arboveil.toml"), "version=2\nproject='doctor'\n")
	mustWriteFile(t, filepath.Join(root, ".claude", "settings.json"), `{"hooks":`)
	code, result, raw := runDoctorJSON(t, root, t.TempDir())
	if result.OK || code != 1 {
		t.Fatalf("exit %d: %s", code, raw)
	}
	check := findDoctorCheck(t, result.Checks, "hook_json", raw)
	if check.Status != "fail" || check.Message != "unexpected end of JSON input" {
		t.Fatalf("unexpected hook diagnosis: %+v", check)
	}
}

// Doctor inspects absent and existing state.db read-only without initializing a writer or lock.
func TestDoctorReadOnlyStateDB(t *testing.T) {
	root := t.TempDir()
	runGitClean(t, root, "init")
	mustWriteFile(t, filepath.Join(root, "arboveil.toml"), fmt.Sprintf("version=2\nproject='doctor'\n[proxy]\nport=%d\n", pickFreePort(t)))

	absentHome := t.TempDir()
	code, result, raw := runDoctorJSON(t, root, absentHome)
	if !result.OK || code != 0 {
		t.Fatalf("doctor with absent state failed (exit %d): %s", code, raw)
	}
	if check := findDoctorCheck(t, result.Checks, "state_db", raw); check.Status != "ok" {
		t.Fatalf("expected ok state_db check for absent db, got %+v", check)
	}
	for _, name := range []string{"state.db", "writer.lock"} {
		if _, err := os.Stat(filepath.Join(absentHome, name)); !os.IsNotExist(err) {
			t.Fatalf("read-only doctor created %s (err=%v)", name, err)
		}
	}

	// Doctor must succeed on an active WAL database while the daemon holds writer.lock.
	activeHome := t.TempDir()
	d, err := daemon.Start(daemon.Options{HomeDir: activeHome, ProxyPort: pickFreePort(t)})
	if err != nil {
		t.Fatalf("daemon.Start failed: %v", err)
	}
	defer d.Shutdown()
	code, result, raw = runDoctorJSON(t, root, activeHome)
	if !result.OK || code != 0 {
		t.Fatalf("doctor with active daemon failed (exit %d): %s", code, raw)
	}
	if check := findDoctorCheck(t, result.Checks, "state_db", raw); check.Status != "ok" {
		t.Fatalf("expected ok state_db check for active WAL db, got %+v", check)
	}
	d.Shutdown()

	// Non-WAL state.db must fail without migrating or creating writer.lock.
	nonWALHome := t.TempDir()
	dbPath := filepath.Join(nonWALHome, "state.db")
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s", filepath.ToSlash(dbPath)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE t (id INTEGER PRIMARY KEY);`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	code, result, raw = runDoctorJSON(t, root, nonWALHome)
	if result.OK || code != 1 {
		t.Fatalf("expected failure for non-WAL state.db, got exit %d: %s", code, raw)
	}
	check := findDoctorCheck(t, result.Checks, "state_db", raw)
	if check.Status != "fail" || check.Message != "state.db is not in WAL mode" {
		t.Fatalf("unexpected non-WAL state_db check: %+v", check)
	}
	if _, err := os.Stat(filepath.Join(nonWALHome, "writer.lock")); !os.IsNotExist(err) {
		t.Fatalf("read-only doctor created writer.lock (err=%v)", err)
	}
}
