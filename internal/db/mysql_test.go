package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/niks0501/arboveil/internal/config"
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
	return conn, Options{Config: config.DatabaseConfig{Mode: "mysql", EnvKey: "DB_DATABASE"}, MainEnv: map[string]string{"DB_DATABASE": base, "DB_HOST": host, "DB_PORT": port}, MainRepoRoot: t.TempDir(), WorktreeRoot: t.TempDir(), Project: "shop", Slug: "checkout"}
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
