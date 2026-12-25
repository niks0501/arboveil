package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
)

// ARBO-161 part 6: every service, the first launched included, is told where
// each sibling listens and which browser origins are the worktree's own.
func TestServicesLearnSiblingURLsAndAllowedOrigins(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node required")
	}
	root := t.TempDir()
	const script = `const e=process.env;
require('fs').writeFileSync(e.ARBOVEIL_SERVICE+'.env',[e.ARBOVEIL_INTERNAL_URL_API,e.ARBOVEIL_INTERNAL_URL_WEB_APP,e.ARBOVEIL_ALLOWED_ORIGINS].join('\n'));
require('net').createServer().listen(+e.PORT,'127.0.0.1',()=>console.log('ready'));`
	if err := os.WriteFile(filepath.Join(root, "s.js"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Services: map[string]config.ServiceConfig{
		"api":     {Cmd: "node s.js", Ready: "regex:ready"},
		"Web-app": {Cmd: "node s.js", Ready: "regex:ready", DependsOn: []string{"api"}},
	}}
	m := NewManager(nil)
	defer m.StopAll()
	statuses, err := m.StartWorktree(context.Background(), StartOptions{WorktreeKey: root, WorktreePath: root, Project: "shop", Slug: "cart", ProxyPort: 1355, Config: cfg, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	url := map[string]string{}
	for _, s := range statuses {
		url[s.Name] = "http://127.0.0.1:" + strconv.Itoa(s.Port)
	}
	want := url["api"] + "\n" + url["Web-app"] + "\n" +
		"http://cart.shop.localhost:1355,http://web-app.cart.shop.localhost:1355,http://api.cart.shop.localhost:1355"
	for _, name := range []string{"api", "Web-app"} {
		got, err := os.ReadFile(filepath.Join(root, name+".env"))
		if err != nil || string(got) != want {
			t.Errorf("%s saw %q (%v), want %q", name, got, err, want)
		}
	}
}

// ARBO-161 part 6: a port taken by someone else restarts the whole stack, so
// that no service keeps a sibling's abandoned URL.
func TestPortRaceRestartsEveryService(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node required")
	}
	root := t.TempDir()
	const api = `const fs=require('fs'),e=process.env;
fs.appendFileSync('api.ports',e.PORT+'\n');
require('net').createServer().listen(+e.PORT,'127.0.0.1',()=>console.log('ready'));`
	const web = `const fs=require('fs'),e=process.env;
fs.appendFileSync('web.saw',e.ARBOVEIL_INTERNAL_URL_API+'\n');
if(!fs.existsSync('raced')){fs.writeFileSync('raced','');console.error('listen EADDRINUSE: address already in use');process.exit(1)}
require('net').createServer().listen(+e.PORT,'127.0.0.1',()=>console.log('ready'));`
	for name, body := range map[string]string{"api.js": api, "web.js": web} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Services: map[string]config.ServiceConfig{
		"api": {Cmd: "node api.js", Ready: "regex:^ready"},
		"web": {Cmd: "node web.js", Ready: "regex:^ready", DependsOn: []string{"api"}},
	}}
	m := NewManager(nil)
	defer m.StopAll()
	statuses, err := m.StartWorktree(context.Background(), StartOptions{WorktreeKey: root, WorktreePath: root, Config: cfg, Timeout: 10 * time.Second})
	if err != nil || len(statuses) != 2 {
		t.Fatalf("%+v %v", statuses, err)
	}
	ports, _ := os.ReadFile(filepath.Join(root, "api.ports"))
	saw, _ := os.ReadFile(filepath.Join(root, "web.saw"))
	launched := strings.Fields(string(ports))
	told := strings.Fields(string(saw))
	if len(launched) != 2 || len(told) != 2 || told[1] != "http://127.0.0.1:"+launched[1] {
		t.Fatalf("api launched on %v, web was told %v", launched, told)
	}
	// The abandoned attempt's ports are no longer held.
	m.mu.Lock()
	held := len(m.reservedPorts)
	m.mu.Unlock()
	if held != 2 {
		t.Fatalf("%d ports reserved, want the 2 in use", held)
	}
}
