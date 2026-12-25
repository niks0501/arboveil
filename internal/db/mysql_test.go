package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"github.com/niks0501/arboveil/internal/envfile"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/supervisor"
)

func disposableMySQL(t *testing.T) (*sql.DB, Options) {
	t.Helper()
	addr := os.Getenv("ARBOVEIL_TEST_MYSQL")
	if addr == "" {
		t.Skip("set ARBOVEIL_TEST_MYSQL to a disposable loopback MariaDB server")
	}
	host, port, e := net.SplitHostPort(addr)
	if e != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%x", id)
	conn, e := sql.Open("mysql", "root@tcp("+addr+")/")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { conn.Close() })
	if _, e = conn.Exec("CREATE DATABASE " + base); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if _, e := conn.Exec("DROP DATABASE " + base); e != nil {
			t.Error(e)
		}
	})
	return conn, Options{Ledger: memoryLedger{}, Config: config.DatabaseConfig{Mode: "mysql", EnvKey: "DB_DATABASE"}, MainEnv: map[string]string{"DB_DATABASE": base, "DB_HOST": host, "DB_PORT": port}, MainRepoRoot: t.TempDir(), WorktreeRoot: t.TempDir(), Project: "shop", Slug: "checkout"}
}

// Phase 2 no-command clones must enforce relationships and never redirect
// view reads or trigger writes into the golden schema.
func TestMySQLCloneObjects(t *testing.T) {
	conn, o := disposableMySQL(t)
	src := o.MainEnv["DB_DATABASE"]
	exec := func(q string) {
		t.Helper()
		if _, e := conn.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	exec("CREATE TABLE " + src + ".products (id INT PRIMARY KEY)")
	exec("CREATE TABLE " + src + ".items (product INT, FOREIGN KEY(product) REFERENCES " + src + ".products(id))")
	exec("CREATE TABLE " + src + ".audit (product INT)")
	exec("INSERT INTO " + src + ".products VALUES(1)")
	exec("INSERT INTO " + src + ".items VALUES(1)")
	exec("CREATE VIEW " + src + ".orders AS SELECT product FROM " + src + ".items")
	exec("CREATE VIEW " + src + ".basket AS SELECT product FROM " + src + ".orders")
	exec("CREATE TRIGGER " + src + ".record_sale AFTER INSERT ON " + src + ".items FOR EACH ROW INSERT INTO " + src + ".audit VALUES(NEW.product)")
	res, e := Provision(t.Context(), o, false)
	if e != nil {
		t.Fatal(e)
	}
	dst := res.DBName
	defer exec("DROP DATABASE " + dst)
	_, e = conn.Exec("INSERT INTO " + dst + ".items VALUES(2)")
	var sqlErr *mysql.MySQLError
	if !errors.As(e, &sqlErr) || sqlErr.Number != 1452 {
		t.Fatalf("missing FK enforcement: %v", e)
	}
	exec("INSERT INTO " + dst + ".products VALUES(2)")
	exec("INSERT INTO " + dst + ".items VALUES(2)")
	for table, want := range map[string]int{dst + ".basket": 2, dst + ".audit": 1, src + ".audit": 0, src + ".basket": 1} {
		var n int
		if e := conn.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); e != nil || n != want {
			t.Fatalf("%s: got %d, want %d (%v)", table, n, want, e)
		}
		t.Logf("%s rows=%d", table, n)
	}
	t.Log("invalid child rejected with 1452; valid clone-only parent accepted")
}

// Phase 2 warm pool: only one caller may receive a migrated standby, and
// editing a migration in the requesting checkout must invalidate it.
func TestMySQLStandby(t *testing.T) {
	conn, o := disposableMySQL(t)
	var p Standbys
	defer p.Close()
	o.Config.MigrateCmd = "node migrate.js"
	o.WorktreeEnv = o.MainEnv
	write := func(file, body string) {
		if e := os.WriteFile(filepath.Join(o.WorktreeRoot, file), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("migrate.js", `require('child_process').execFileSync('mariadb',['--no-defaults','-h127.0.0.1','-P'+process.env.DB_PORT,'-uroot',process.env.DB_DATABASE],{input:require('fs').readFileSync('schema.sql')})`)
	write("schema.sql", "CREATE TABLE orders(id INT); INSERT INTO orders VALUES(1);")
	fill := func() {
		t.Helper()
		p.Refill(t.Context(), o)
		p.workers.Wait()
		if s := p.projects[project{o.MainRepoRoot, o.Project}]; s == nil || s.ready == nil {
			t.Fatal("no migrated spare")
		}
	}
	fill()
	var wg sync.WaitGroup
	claims := make(chan string, 8)
	for range 8 {
		wg.Go(func() {
			request := o
			if id := p.Claim(&request); id != "" {
				claims <- id
			}
		})
	}
	wg.Wait()
	close(claims)
	if len(claims) != 1 {
		t.Fatalf("got %d claims", len(claims))
	}
	o.Slug = <-claims
	res, e := Provision(t.Context(), o, false)
	if e != nil {
		t.Fatal(e)
	}
	defer Drop(context.Background(), o, res.DBName, "")
	var id int
	if e = conn.QueryRow("SELECT id FROM " + res.DBName + ".orders").Scan(&id); e != nil || id != 1 {
		t.Fatalf("migration: %v %d", e, id)
	}
	fill()
	write("schema.sql", "CREATE TABLE products(id INT);")
	if p.Claim(&o) != "" {
		t.Fatal("stale migration claimed")
	}
	fill()
	start := time.Now()
	o.Slug = p.Claim(&o)
	elapsed := time.Since(start)
	if o.Slug == "" {
		t.Fatal("missing replacement")
	}
	name, _, _ := ResolveTarget(o)
	defer Drop(context.Background(), o, name, "")
	if e = conn.QueryRow("SELECT COUNT(*) FROM " + name + ".products").Scan(&id); e != nil || id != 0 {
		t.Fatalf("replacement migration: %v %d", e, id)
	}
	t.Logf("one of eight won; changed schema rejected, replenished and claimed in %s", elapsed)
	if elapsed >= 20*time.Millisecond {
		t.Errorf("claim time %s", elapsed)
	}
}

// Removing a checkout must drain its migration even while it waits on a schema lock.
func TestMySQLStandbyCancellation(t *testing.T) {
	conn, o := disposableMySQL(t)
	lock := o.MainEnv["DB_DATABASE"]
	var held int
	if e := conn.QueryRow("SELECT GET_LOCK(?,0)", lock).Scan(&held); e != nil || held != 1 {
		t.Fatal("schema lock", e)
	}
	defer conn.Exec("SELECT RELEASE_LOCK(?)", lock)
	var pool Standbys
	defer pool.Close()
	o.Config.MigrateCmd = "node migrate.js"
	o.WorktreeEnv = o.MainEnv
	script := `const fs=require('fs');fs.writeFileSync('migration.pid',String(process.pid));
 require('child_process').execFileSync('mariadb',['--no-defaults','-h127.0.0.1','-P'+process.env.DB_PORT,'-uroot',process.env.DB_DATABASE],{input:"SELECT GET_LOCK('` + lock + `',30);"});`
	if e := os.WriteFile(filepath.Join(o.WorktreeRoot, "migrate.js"), []byte(script), 0600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	pool.Refill(ctx, o)
	var pid int
	for pid == 0 {
		if b, e := os.ReadFile(filepath.Join(o.WorktreeRoot, "migration.pid")); e == nil {
			pid, _ = strconv.Atoi(string(b))
		}
		select {
		case <-ctx.Done():
			t.Fatal("migration did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	pool.CancelWorktree(o.WorktreeRoot)
	if supervisor.IsPIDAlive(pid) {
		t.Fatal("migration still owns the checkout")
	}
	if ctx.Err() != nil {
		t.Fatal("migration ran until deadline")
	}
	if id := pool.Claim(&o); id != "" {
		t.Fatal("cancelled standby published")
	}
}

// Intent (spare collection): a spare is recorded only once arboveil has created it, and a failed build
// removes the spare, its shadow and the record.
func TestMySQLFailedSpareLeavesNothing(t *testing.T) {
	admin, o := disposableMySQL(t)
	base, port := o.MainEnv["DB_DATABASE"], o.MainEnv["DB_PORT"]
	there := func(name string) bool {
		var n int
		if err := admin.QueryRow("SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?", name).Scan(&n); err != nil {
			t.Error(err)
		}
		return n == 1
	}
	ledger := &spareLedger{memoryLedger: memoryLedger{}, there: there, retired: make(chan string, 2)}
	o.Ledger = ledger
	o.Config.MigrateCmd = "exit 1"
	o.CallerEnv = []string{}
	o.WorktreeEnv = map[string]string{"SHADOW_DATABASE_URL": "mysql://root@127.0.0.1:" + port + "/shadow"}
	p := &Standbys{}
	defer p.Close()
	p.Refill(context.Background(), o)
	for range 2 {
		select {
		case <-ledger.retired:
		case <-time.After(time.Minute):
			t.Fatalf("the failed spare of %s was not retired", base)
		}
	}
	spare := ledger.spare
	if spare == "" || !ledger.existed || !ledger.standing || there(spare) || there(envfile.ShadowName(spare)) {
		t.Fatalf("recorded %q (existed %v, standing %v), spare left %v, shadow left %v", spare, ledger.existed, ledger.standing, there(spare), there(envfile.ShadowName(spare)))
	}
}

// Intent (MySQL ownership): a database keeps its proof when its tables are dropped, as a fresh migration
// drops them, and loses it when something else makes it again under the same name, the shadow too.
func TestMySQLRecreatedDatabaseIsLeft(t *testing.T) {
	admin, o := disposableMySQL(t)
	ctx := context.Background()
	o.Ledger, o.CallerEnv = memoryLedger{}, []string{}
	wtDB := SanitizeDBName(o.MainEnv["DB_DATABASE"], o.Slug)
	shadow := envfile.ShadowName(wtDB)
	o.WorktreeEnv = map[string]string{"SHADOW_DATABASE_URL": "mysql://root@127.0.0.1:" + o.MainEnv["DB_PORT"] + "/" + shadow}
	dropAfter(t, admin, wtDB)
	dropAfter(t, admin, shadow)
	exec := func(queries ...string) {
		t.Helper()
		for _, q := range queries {
			if _, err := admin.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	there := func(name string) int {
		t.Helper()
		var n int
		if err := admin.QueryRow("SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?", name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := Provision(ctx, o, false); err != nil {
		t.Fatal(err)
	}
	exec("CREATE TABLE `"+wtDB+"`.mine (id INT)", "DROP TABLE `"+wtDB+"`.mine")
	if _, err := Provision(ctx, o, false); err != nil {
		t.Fatalf("the repeat run: %v", err)
	}

	exec("DROP DATABASE `"+shadow+"`", "CREATE DATABASE `"+shadow+"`")
	_, err := Provision(ctx, o, false)
	requireCode(t, err, "SHADOW_DB_NOT_OWNED")
	exec("DROP DATABASE `"+wtDB+"`", "CREATE DATABASE `"+wtDB+"`")
	for _, reset := range []bool{false, true} {
		_, err = Provision(ctx, o, reset)
		requireCode(t, err, "DB_NOT_OWNED")
	}
	if err := Drop(ctx, o, wtDB, ""); err != nil {
		t.Fatal(err)
	}
	if there(wtDB) != 1 || there(shadow) != 1 {
		t.Fatalf("recreated databases left: %d, shadow %d", there(wtDB), there(shadow))
	}
}

// Intent (uncertain ownership): a database that only has the name a branch would be given is someone
// else's, so it is neither used, reset nor removed.
func TestMySQLUnrecordedDatabaseIsLeft(t *testing.T) {
	admin, o := disposableMySQL(t)
	ctx := context.Background()
	o.CallerEnv = []string{}
	wtDB := SanitizeDBName(o.MainEnv["DB_DATABASE"], o.Slug)
	if _, err := admin.Exec("CREATE DATABASE `" + wtDB + "`"); err != nil {
		t.Fatal(err)
	}
	dropAfter(t, admin, wtDB)
	if _, err := admin.Exec("CREATE TABLE `" + wtDB + "`.theirs (id INT)"); err != nil {
		t.Fatal(err)
	}
	for _, reset := range []bool{false, true} {
		_, err := Provision(ctx, o, reset)
		requireCode(t, err, "DB_NOT_OWNED")
	}
	requireCode(t, CheckTarget(ctx, o), "DB_NOT_OWNED")
	var left []string
	o.Kept = func(name string) { left = append(left, name) }
	if err := Drop(ctx, o, wtDB, ""); err != nil || !slices.Contains(left, wtDB) {
		t.Fatalf("drop left %v, %v", left, err)
	}
	var n int
	if err := admin.QueryRow("SELECT COUNT(*) FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME='theirs'", wtDB).Scan(&n); err != nil || n != 1 {
		t.Fatalf("their table = %d, %v", n, err)
	}
}

func dropAfter(t *testing.T, admin *sql.DB, name string) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			t.Error(err)
		}
	})
}

// spareLedger notes whether the spare existed when it was recorded, and each record retired.
type spareLedger struct {
	memoryLedger
	there   func(string) bool
	spare   string
	existed bool
	// standing is whether the spare was still there when its cleanup asked for it.
	standing bool
	retired  chan string
}

func (l *spareLedger) Created(name, identity string) error {
	if strings.Contains(name, "_av_warm_") {
		l.spare, l.existed = name, l.there(name)
	}
	return l.memoryLedger.Created(name, identity)
}

// Owns is what a cleanup asks before its DROP, so a spare already gone by then was dropped twice.
func (l *spareLedger) Owns(name, identity string) (bool, error) {
	if name == l.spare {
		l.standing = l.there(name)
	}
	return l.memoryLedger.Owns(name, identity)
}

func (l *spareLedger) Forget(name string) error {
	err := l.memoryLedger.Forget(name)
	l.retired <- name
	return err
}

// Intent (MySQL ownership): a failed build removes only the database that still carries its mark, and a
// shadow that could not be recorded is not left behind.
func TestMySQLFailedBuildDropsOnlyItsOwn(t *testing.T) {
	admin, o := disposableMySQL(t)
	ctx := context.Background()
	o.Ledger, o.CallerEnv, o.Config.MigrateCmd = memoryLedger{}, []string{}, "exit 1"
	wtDB := SanitizeDBName(o.MainEnv["DB_DATABASE"], o.Slug)
	dropAfter(t, admin, wtDB)
	o.onCreate = func(name, identity string) error {
		for _, q := range []string{"DROP DATABASE `" + name + "`", "CREATE DATABASE `" + name + "`"} {
			if _, err := admin.Exec(q); err != nil {
				return err
			}
		}
		return o.created(name, identity)
	}
	_, err := Provision(ctx, o, false)
	requireCode(t, err, "MYSQL_MIGRATE_FAILED")
	there := func(name string) int {
		t.Helper()
		var n int
		if err := admin.QueryRow("SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?", name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if there(wtDB) != 1 {
		t.Fatal("the failed build dropped a database that took its name")
	}

	shadow := envfile.ShadowName(wtDB)
	dropAfter(t, admin, shadow)
	o.Ledger = refusingLedger{memoryLedger{}}
	if err := ensureMySQLShadow(ctx, admin, o, shadow); !errors.Is(err, errRefused) {
		t.Fatalf("unrecorded shadow: %v", err)
	}
	if there(shadow) != 0 {
		t.Fatal("the unrecorded shadow was left")
	}
}

var errRefused = errors.New("the record cannot be written")

type refusingLedger struct{ memoryLedger }

func (refusingLedger) Created(string, string) error { return errRefused }
