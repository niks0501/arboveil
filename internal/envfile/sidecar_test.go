package envfile

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

func isolatedEnv(t *testing.T, main string, cfg *config.Config, slug string, compose bool) *Document {
	t.Helper()
	mainDir, wtDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(mainDir, ".env"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	if compose {
		if err := os.WriteFile(filepath.Join(mainDir, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, RewriteContext{WorktreeSlug: slug, MainEnv: Parse(main).Map()}, redact.NewMasker()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(wtDir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return Parse(string(raw))
}

func sidecarConfig() *config.Config {
	return &config.Config{
		Project: "shop",
		Env:     config.EnvConfig{Files: []string{".env"}, DefaultPolicy: "copy-safe", Rewrite: map[string]string{"ASSET_HOST": "assets.${SLUG_DNS}.localhost"}},
		Guard:   config.GuardConfig{StorageIsolate: true},
	}
}

// Intent (ARBO-161 part 8): with sidecars on this computer, each worktree gets
// its own bucket, search prefix, LocalStack account and Compose project name.
func TestIsolateLocalSidecars(t *testing.T) {
	const main = "AWS_ENDPOINT_URL=http://127.0.0.1:4566\nAWS_ACCESS_KEY_ID=test\nAWS_BUCKET=shop-uploads\n" +
		"SCOUT_DRIVER=meilisearch\nSCOUT_PREFIX=shop_\nMEILISEARCH_HOST=http://localhost:7700\n"
	doc := isolatedEnv(t, main, sidecarConfig(), "feat-x-1a2b", true)
	for k, want := range map[string]string{
		"AWS_BUCKET":            "shop-uploads-av-feat-x-1a2b",
		"SCOUT_PREFIX":          "shop_av_feat_x_1a2b_",
		"MEILISEARCH_PREFIX":    "",
		"AWS_SECRET_ACCESS_KEY": "test",
		"COMPOSE_PROJECT_NAME":  "shop_av_feat-x-1a2b",
		"ASSET_HOST":            "assets.feat-x-1a2b.localhost",
	} {
		if got, _ := doc.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	account, _ := doc.Get("AWS_ACCESS_KEY_ID")
	if !regexp.MustCompile(`^\d{12}$`).MatchString(account) || account == "000000000000" {
		t.Errorf("AWS_ACCESS_KEY_ID = %q, want a 12-digit account", account)
	}
	for slug, same := range map[string]bool{"feat-x-1a2b": true, "feat-y-3c4d": false} {
		other, _ := isolatedEnv(t, main, sidecarConfig(), slug, false).Get("AWS_ACCESS_KEY_ID")
		if (other == account) != same {
			t.Errorf("account for %s is %s, the first worktree's is %s", slug, other, account)
		}
	}
	// S3 bucket names stop at 63 characters.
	long, _ := isolatedEnv(t, "S3_ENDPOINT=localhost:9000\nS3_BUCKET="+strings.Repeat("a", 60)+"\n", sidecarConfig(), "feat-x-1a2b", false).Get("S3_BUCKET")
	if len(long) > 63 || !strings.HasPrefix(long, "aaaa") {
		t.Errorf("long bucket = %q (%d)", long, len(long))
	}
}

// Intent (ARBO-161 part 8, "loopback-gated"): names that may be real cloud
// resources, keys the config shares and MinIO's credentials are left as they
// are, and a repository without Compose gets no project name.
func TestSidecarsLeaveRemoteAndSharedValues(t *testing.T) {
	shared := sidecarConfig()
	shared.Env.Share = []string{"AWS_BUCKET"}
	unguarded := sidecarConfig()
	unguarded.Guard.StorageIsolate = false
	for name, c := range map[string]struct {
		main string
		cfg  *config.Config
	}{
		"real AWS":          {"AWS_BUCKET=shop-uploads\nAWS_ACCESS_KEY_ID=test\n", sidecarConfig()},
		"remote endpoint":   {"AWS_ENDPOINT_URL=https://s3.eu-west-1.amazonaws.com\nAWS_BUCKET=shop-uploads\nMEILISEARCH_HOST=https://search.example.com\n", sidecarConfig()},
		"one remote of two": {"AWS_ENDPOINT_URL=http://127.0.0.1:9000\nAWS_ENDPOINT_URL_S3=https://s3.example.com\nAWS_BUCKET=shop-uploads\n", sidecarConfig()},
		"shared key":        {"AWS_ENDPOINT=http://localhost:9000\nAWS_BUCKET=shop-uploads\n", shared},
		"guard off":         {"AWS_ENDPOINT=http://localhost:9000\nAWS_BUCKET=shop-uploads\n", unguarded},
		"MinIO key":         {"AWS_ENDPOINT_URL=http://127.0.0.1:9000\nAWS_ACCESS_KEY_ID=minioadmin\n", sidecarConfig()},
	} {
		doc := isolatedEnv(t, c.main, c.cfg, "feat-x-1a2b", false)
		for k, want := range Parse(c.main).Map() {
			if got, _ := doc.Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", name, k, got, want)
			}
		}
		for _, k := range []string{"MEILISEARCH_PREFIX", "AWS_SECRET_ACCESS_KEY", "COMPOSE_PROJECT_NAME"} {
			if got, ok := doc.Get(k); ok {
				t.Errorf("%s: added %s = %q", name, k, got)
			}
		}
	}
}
