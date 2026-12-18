package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

// The two independent peers must both start before either can report ready.
// A serial launcher deadlocks at the first probe; an early consumer exits instead of passing.
func TestServiceWaves(t *testing.T) {
	if _, e := exec.LookPath("node"); e != nil {
		t.Skip("Node required for peer handshake")
	}
	root := t.TempDir()
	const script = `const fs=require('node:fs');
const name=process.env.ARBOVEIL_SERVICE;
fs.writeFileSync(name+'.pid',String(process.pid));
function ready(){fs.writeFileSync(name+'.ready','yes');console.log('ready')}
if(name==='frontend'){
 if(!fs.existsSync('api.ready')||!fs.existsSync('worker.ready'))process.exit(2);
 ready();
}else{
 const peer=name==='worker'?'api':'worker';
 const timer=setInterval(()=>{if(fs.existsSync(peer+'.pid')){clearInterval(timer);ready()}},5);
}
process.stdin.resume();require('node:net').createServer().listen(Number(process.env.PORT),'127.0.0.1');`
	if e := os.WriteFile(filepath.Join(root, "peer.js"), []byte(script), 0600); e != nil {
		t.Fatal(e)
	}
	cfg := &config.Config{Services: map[string]config.ServiceConfig{}}
	for _, name := range []string{"api", "worker", "frontend"} {
		svc := config.ServiceConfig{Cmd: "node peer.js", Ready: "regex:ready"}
		if name == "frontend" {
			svc.DependsOn = []string{"api", "worker"}
		}
		cfg.Services[name] = svc
	}
	m := NewManager(redact.NewMasker())
	defer m.StopAll()
	statuses, e := m.StartWorktree(context.Background(), StartOptions{WorktreeKey: root, WorktreePath: root, Config: cfg, Timeout: 3 * time.Second})
	if e != nil || len(statuses) != 3 {
		t.Fatalf("wave startup: %+v %v", statuses, e)
	}
	for _, s := range statuses {
		b, e := os.ReadFile(filepath.Join(root, s.Name+".pid"))
		if e != nil || s.Status != "running" || runtime.GOOS == "windows" && string(b) != strconv.Itoa(s.PID) {
			t.Fatalf("expected direct running peer, got %+v node pid %s: %v", s, b, e)
		}
		t.Logf("%s: pid %d, node pid %s, start %s", s.Name, s.PID, b, s.StartedAt)
	}
}
