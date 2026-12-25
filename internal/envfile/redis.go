package envfile

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/niks0501/arboveil/internal/redisdb"
)

// The order picks the server a worktree's database is scoped to.
var RedisURLKeys = []string{"REDIS_URL", "REDIS_URI", "SIDEKIQ_REDIS_URL", "CELERY_BROKER_URL", "CELERY_RESULT_BACKEND"}

var redisPrefixKeys = []string{"REDIS_PREFIX", "HORIZON_PREFIX", "BULLMQ_PREFIX", "CELERY_PREFIX"}

// RedisSettings is what an environment says about the Redis server it uses.
type RedisSettings struct {
	// Present says the environment uses Redis at all.
	Present bool
	// Identified says a Redis URL or REDIS_HOST names the server; without it
	// Endpoint is only the local default and nothing there may be probed or flushed.
	Identified         bool
	Endpoint           string // host:port
	Username, Password string
	TLS, Cluster       bool
	databases          []redisDatabase
}

type redisDatabase struct {
	endpoint string
	db       int
}

// DatabasesOn lists the databases the environment names on endpoint's server.
func (s RedisSettings) DatabasesOn(endpoint string) map[int]bool {
	used := map[int]bool{}
	for _, d := range s.databases {
		if redisdb.SameServer(d.endpoint, endpoint) {
			used[d.db] = true
		}
	}
	return used
}

func parseRedisURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, false
	}
	switch strings.ToLower(u.Scheme) {
	case "redis", "rediss", "valkey":
		return u, true
	}
	return nil, false
}

// RedisEndpoint normalizes host and port so two spellings of one address compare
// equal. A literal address stays the one to dial.
func RedisEndpoint(host, port string) string {
	host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if host == "" || host == "localhost" {
		host = "127.0.0.1"
	} else if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	if port = strings.TrimSpace(port); port == "" {
		port = "6379"
	} else if n, err := strconv.Atoi(port); err == nil {
		port = strconv.Itoa(n)
	}
	return net.JoinHostPort(host, port)
}

func redisValue(env map[string]string, key string) string {
	if v := strings.TrimSpace(env[key]); !strings.EqualFold(v, "null") {
		return v
	}
	return ""
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// namedHost returns REDIS_HOST and REDIS_PORT when they are a plain host and
// port. Anything else, such as a URL with a password, is dropped: the endpoint
// is stored and shown.
func namedHost(env map[string]string) (host, port string, ok bool) {
	host = strings.Trim(strings.TrimPrefix(redisValue(env, "REDIS_HOST"), "tls://"), "[]")
	port = redisValue(env, "REDIS_PORT")
	if n, err := strconv.Atoi(port); port != "" && (err != nil || n < 1 || n > 65535) {
		return "", "", false
	}
	if host != "" && net.ParseIP(host) == nil && !hostName.MatchString(host) {
		return "", "", false
	}
	return host, port, true
}

// hostEndpoint is what a client configured by REDIS_HOST and REDIS_PORT dials.
func hostEndpoint(env map[string]string) string {
	host, port, _ := namedHost(env)
	return RedisEndpoint(host, port)
}

// LeaseServes reports whether every way env selects a numbered database reaches
// endpoint, so REDIS_DB cannot land on a server the lease does not cover.
func LeaseServes(env map[string]string, endpoint string) bool {
	return ReadRedis(env).Endpoint == endpoint && (redisValue(env, "REDIS_HOST") == "" || hostEndpoint(env) == endpoint)
}

// ReadRedis reads the Redis settings out of an environment.
func ReadRedis(env map[string]string) RedisSettings {
	var s RedisSettings
	host := redisValue(env, "REDIS_HOST")
	s.Endpoint = hostEndpoint(env)
	s.TLS = strings.HasPrefix(host, "tls://")
	s.Username, s.Password = redisValue(env, "REDIS_USERNAME"), redisValue(env, "REDIS_PASSWORD")
	named, _, valid := namedHost(env)
	s.Identified = valid && named != ""
	// REDIS_URL outranks the host, the host outranks a queue's URL, and a broken
	// URL leaves the server unknown.
	for _, key := range RedisURLKeys {
		if host != "" && key != "REDIS_URL" && key != "REDIS_URI" {
			break
		}
		value := redisValue(env, key)
		u, ok := parseRedisURL(value)
		if !ok {
			// REDIS_URL and REDIS_URI only ever name Redis; the others may name another broker.
			if value != "" && (key == "REDIS_URL" || key == "REDIS_URI") || strings.HasPrefix(strings.ToLower(value), "redis") || strings.HasPrefix(strings.ToLower(value), "valkey") {
				s.Identified = false
				break
			}
			continue
		}
		s.Cluster = strings.Contains(u.Host, ",")
		s.Endpoint = RedisEndpoint(u.Hostname(), u.Port())
		s.TLS = strings.EqualFold(u.Scheme, "rediss")
		s.Username = u.User.Username()
		s.Password, _ = u.User.Password()
		s.Identified = u.Hostname() != ""
		break
	}
	database := func(endpoint, v string) {
		if n, err := strconv.Atoi(v); err == nil {
			s.databases = append(s.databases, redisDatabase{endpoint, n})
		}
	}
	for key := range env {
		value := redisValue(env, key)
		if strings.HasPrefix(key, "REDIS_") {
			s.Present = true
		}
		if strings.HasPrefix(key, "REDIS_") && strings.HasSuffix(key, "_DB") || strings.HasSuffix(key, "_REDIS_DB") {
			database(s.Endpoint, value)
			if host != "" {
				database(hostEndpoint(env), value)
			}
		}
		if u, ok := parseRedisURL(value); ok {
			s.Present = true
			endpoint := RedisEndpoint(u.Hostname(), u.Port())
			database(endpoint, strings.Trim(u.Path, "/"))
			database(endpoint, u.Query().Get("db"))
		}
	}
	switch strings.ToLower(redisValue(env, "REDIS_CLUSTER")) {
	case "true", "1":
		s.Cluster = true
	}
	if redisValue(env, "REDIS_CLUSTER_NODES") != "" || redisValue(env, "REDIS_CLUSTER_URL") != "" || redisValue(env, "REDIS_CLUSTER_URLS") != "" {
		s.Present, s.Cluster = true, true
	}
	return s
}

// RewriteRedisURL points a Redis URL at database db (1..15), keeping the rest.
func RewriteRedisURL(raw string, db int) (string, bool) {
	u, ok := parseRedisURL(raw)
	if !ok || db < 1 || db > 15 {
		return raw, false
	}
	u.Path, u.RawPath = "/"+strconv.Itoa(db), ""
	// Some clients let ?db= override the path.
	if q := u.Query(); q.Has("db") {
		q.Set("db", strconv.Itoa(db))
		u.RawQuery = q.Encode()
	}
	return u.String(), true
}

// redisURL builds the worktree's URL for an environment that only names host and port.
func redisURL(s RedisSettings, db int) string {
	u := url.URL{Scheme: "redis", Host: s.Endpoint}
	if s.TLS {
		u.Scheme = "rediss"
	}
	if s.Password != "" {
		u.User = url.UserPassword(s.Username, s.Password)
	}
	if db > 0 {
		u.Path = "/" + strconv.Itoa(db)
	}
	return u.String()
}

// RedisPrefix is the key prefix that separates a worktree sharing a database.
func RedisPrefix(slug string) string {
	return "av_" + strings.ReplaceAll(slug, "-", "_") + "_"
}

// SeparateDatabase reports whether env selects, on main's server, only databases main does not.
func SeparateDatabase(main, env map[string]string) bool {
	endpoint := ReadRedis(main).Endpoint
	used := map[int]bool{}
	for _, s := range connections(main) {
		if s.endpoint == endpoint {
			used[s.db] = true
		}
	}
	for _, s := range connections(env) {
		if s.endpoint == endpoint && used[s.db] {
			return false
		}
	}
	return true
}

// connections lists the database each connection env configures would open, 0 where it names none.
// Settings like REDIS_QUEUE_DB are left out: a hydrate does not move them.
func connections(env map[string]string) []redisDatabase {
	var out []redisDatabase
	for _, key := range RedisURLKeys {
		u, ok := parseRedisURL(redisValue(env, key))
		if !ok {
			continue
		}
		database := strings.Trim(u.Path, "/")
		if q := u.Query(); q.Has("db") {
			database = q.Get("db")
		}
		n, _ := strconv.Atoi(database)
		out = append(out, redisDatabase{RedisEndpoint(u.Hostname(), u.Port()), n})
	}
	if len(out) == 0 || redisValue(env, "REDIS_HOST") != "" {
		n, _ := strconv.Atoi(redisValue(env, "REDIS_DB"))
		out = append(out, redisDatabase{hostEndpoint(env), n})
	}
	return out
}
