package envfile

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// The order picks the server a worktree's database is scoped to.
var redisURLKeys = []string{"REDIS_URL", "REDIS_URI", "SIDEKIQ_REDIS_URL", "CELERY_BROKER_URL", "CELERY_RESULT_BACKEND"}

var redisPrefixKeys = []string{"REDIS_PREFIX", "HORIZON_PREFIX", "BULLMQ_PREFIX", "CELERY_PREFIX"}

// RedisSettings is what an environment says about the Redis server it uses.
type RedisSettings struct {
	// Present is false when nothing names Redis; Endpoint is then the local default.
	Present            bool
	Endpoint           string // host:port, every loopback spelling as 127.0.0.1
	Username, Password string
	TLS, Cluster       bool
	Databases          map[int]bool // databases the environment names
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

// RedisEndpoint normalizes host and port so two spellings of one server compare equal.
func RedisEndpoint(host, port string) string {
	host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if ip := net.ParseIP(host); host == "" || host == "localhost" || ip != nil && ip.IsLoopback() {
		host = "127.0.0.1"
	}
	if port = strings.TrimSpace(port); port == "" {
		port = "6379"
	}
	return net.JoinHostPort(host, port)
}

// ReadRedis reads the Redis settings out of an environment.
func ReadRedis(env map[string]string) RedisSettings {
	s := RedisSettings{Databases: map[int]bool{}}
	value := func(key string) string {
		if v := strings.TrimSpace(env[key]); !strings.EqualFold(v, "null") {
			return v
		}
		return ""
	}
	database := func(v string) {
		if n, err := strconv.Atoi(v); err == nil {
			s.Databases[n] = true
		}
	}
	for key := range env {
		if strings.HasPrefix(key, "REDIS_") {
			s.Present = true
		}
		if strings.HasPrefix(key, "REDIS_") && strings.HasSuffix(key, "_DB") || strings.HasSuffix(key, "_REDIS_DB") {
			database(value(key))
		}
		if u, ok := parseRedisURL(value(key)); ok {
			s.Present = true
			database(strings.Trim(u.Path, "/"))
			database(u.Query().Get("db"))
		}
	}
	switch strings.ToLower(value("REDIS_CLUSTER")) {
	case "true", "1":
		s.Cluster = true
	}
	if value("REDIS_CLUSTER_NODES") != "" || value("REDIS_CLUSTER_URL") != "" || value("REDIS_CLUSTER_URLS") != "" {
		s.Present, s.Cluster = true, true
	}
	for _, key := range redisURLKeys {
		if u, ok := parseRedisURL(value(key)); ok {
			s.Cluster = s.Cluster || strings.Contains(u.Host, ",")
			s.Endpoint = RedisEndpoint(u.Hostname(), u.Port())
			s.TLS = strings.EqualFold(u.Scheme, "rediss")
			s.Username = u.User.Username()
			s.Password, _ = u.User.Password()
			return s
		}
	}
	host := value("REDIS_HOST")
	if rest, ok := strings.CutPrefix(host, "tls://"); ok {
		host, s.TLS = rest, true
	}
	s.Endpoint = RedisEndpoint(host, value("REDIS_PORT"))
	s.Username, s.Password = value("REDIS_USERNAME"), value("REDIS_PASSWORD")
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
