package envfile

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"net/url"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
)

// Sidecar isolation is names only: nothing here opens a connection, so a bucket
// or index the worktree names is created by the application or its own hooks.

var (
	s3EndpointKeys = []string{"AWS_ENDPOINT_URL_S3", "AWS_ENDPOINT_URL", "AWS_ENDPOINT", "AWS_S3_ENDPOINT_URL", "AWS_S3_ENDPOINT", "S3_ENDPOINT", "S3_ENDPOINT_URL", "MINIO_ENDPOINT", "MINIO_URL"}
	s3BucketKeys   = []string{"AWS_BUCKET", "AWS_S3_BUCKET", "AWS_S3_BUCKET_NAME", "AWS_STORAGE_BUCKET_NAME", "S3_BUCKET", "S3_BUCKET_NAME", "MINIO_BUCKET", "MINIO_BUCKET_NAME"}
	meiliHostKeys  = []string{"MEILISEARCH_HOST", "MEILISEARCH_URL", "MEILI_HOST", "MEILI_URL"}
)

// loopbackAddress reports whether a URL, host:port or bare host is on this computer.
func loopbackAddress(v string) (port string, ok bool) {
	if !strings.Contains(v, "://") {
		v = "tcp://" + v
	}
	u, err := url.Parse(v)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	return u.Port(), host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback()
}

// allLoopback is true when at least one key is set and none points elsewhere:
// one remote address means the names may be real cloud resources.
func allLoopback(env map[string]string, keys []string) bool {
	found := false
	for _, k := range keys {
		if v := env[k]; v != "" {
			if _, ok := loopbackAddress(v); !ok {
				return false
			}
			found = true
		}
	}
	return found
}

// dnsSlug is the slug as S3 bucket names and host labels accept it.
func dnsSlug(slug string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(slug)), "-")
}

// worktreeBucket suffixes a bucket name within S3's 63 characters.
func worktreeBucket(base, slug string) string {
	suffix := "-av-" + dnsSlug(slug)
	if strings.HasSuffix(base, suffix) {
		return base
	}
	name := base + suffix
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return strings.TrimRight(name[:56], "-.") + "-" + hex.EncodeToString(sum[:3])
}

// localStackAccount is a stable 12-digit access key, which LocalStack reads as an account ID.
func localStackAccount(project, slug string) string {
	sum := sha256.Sum256([]byte(project + "/" + slug))
	// 000000000000 is LocalStack's default account.
	return fmt.Sprintf("%012d", 1+binary.BigEndian.Uint64(sum[:8])%999_999_999_999)
}

// isolateSidecars renames what worktrees sharing one local MinIO, Meilisearch or
// LocalStack would otherwise all write to, and returns the keys it set. passed is
// the main value a key would reach this file with; kept keys are left as they are.
func isolateSidecars(doc *Document, mainEnv map[string]string, passed func(string) string, kept map[string]struct{}, cfg *config.Config, slug string) []string {
	seen := maps.Clone(mainEnv)
	if seen == nil {
		seen = map[string]string{}
	}
	for k, v := range doc.Map() {
		if v != "" {
			seen[k] = v
		}
	}
	var written []string
	set := func(key, value string) {
		if _, keep := kept[key]; keep {
			return
		}
		doc.Set(key, value)
		written = append(written, key)
	}
	has := func(key string) bool { _, ok := doc.Get(key); return ok }

	if allLoopback(seen, s3EndpointKeys) {
		for _, k := range s3BucketKeys {
			if v, ok := doc.Get(k); ok && v != "" && !strings.Contains(v, "${") {
				set(k, worktreeBucket(v, slug))
			}
		}
	}
	if allLoopback(seen, meiliHostKeys) {
		scout := seen["SCOUT_DRIVER"] == "meilisearch" || seen["SCOUT_PREFIX"] != ""
		// Only a file that configures the search client gets a prefix it lacks.
		configures := has("SCOUT_DRIVER")
		for _, k := range meiliHostKeys {
			configures = configures || has(k)
		}
		prefix := RedisPrefix(slug)
		add := func(key string, used bool) {
			if !used || !configures && !has(key) {
				return
			}
			base, ok := doc.Get(key)
			if !ok {
				base = passed(key)
			}
			if !strings.HasSuffix(base, prefix) {
				set(key, base+prefix)
			}
		}
		add("SCOUT_PREFIX", scout)
		add("MEILISEARCH_PREFIX", !scout || seen["MEILISEARCH_PREFIX"] != "")
	}
	// MinIO checks the access key, so only LocalStack's own port is taken for LocalStack.
	if port, ok := loopbackAddress(seen["AWS_ENDPOINT_URL"]); ok && port == "4566" && (has("AWS_ENDPOINT_URL") || has("AWS_ACCESS_KEY_ID")) {
		set("AWS_ACCESS_KEY_ID", localStackAccount(cfg.Project, slug))
		// SDKs refuse an access key that comes without a secret.
		if seen["AWS_SECRET_ACCESS_KEY"] == "" {
			set("AWS_SECRET_ACCESS_KEY", "test")
		}
	}
	return written
}
