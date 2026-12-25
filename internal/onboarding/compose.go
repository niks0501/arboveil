package onboarding

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
)

// ComposeReport is what a Compose file at the repository root would share between worktrees.
type ComposeReport struct {
	File     string           `json:"file"`
	Services []ComposeService `json:"services"`
	Warnings []ComposeWarning `json:"warnings"`
}

// ComposeService is a backing service recognized by its image.
type ComposeService struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// ComposeWarning is one setting two copies of the stack would collide on.
type ComposeWarning struct {
	Rule    string `json:"rule"` // container_name | host_port | volume_name | network_host | meilisearch_memory
	Target  string `json:"target"`
	Message string `json:"message"`
	// Index is the target's position, from 1, among its section's sorted names.
	Index int `json:"-"`
}

var backingImages = map[string]string{
	"postgres": "postgres", "postgresql": "postgres", "postgis": "postgres", "pgvector": "postgres", "timescaledb": "postgres",
	"mysql": "mysql", "mariadb": "mariadb", "mongo": "mongodb", "mongodb": "mongodb",
	"redis": "redis", "redis-stack": "redis", "redis-stack-server": "redis", "valkey": "redis", "memcached": "memcached",
	"meilisearch": "meilisearch", "typesense": "typesense", "elasticsearch": "elasticsearch", "opensearch": "opensearch",
	"minio": "minio", "localstack": "localstack", "localstack-pro": "localstack", "rabbitmq": "rabbitmq", "kafka": "kafka",
}

var (
	composeVar  = regexp.MustCompile(`\$\{[^}]*\}|\$[A-Za-z_]\w*`)
	composePort = regexp.MustCompile(`^\d+(-\d+)?$`)
)

// LintCompose reads root's Compose file. It returns nil when there is none.
func LintCompose(root string) (*ComposeReport, error) {
	name := config.ComposeFile(root)
	if name == "" {
		return nil, nil
	}
	f, err := os.Open(filepath.Join(root, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s is larger than 1 MiB", name)
	}
	doc := parseYAML(string(data))
	report := &ComposeReport{File: name, Services: []ComposeService{}, Warnings: []ComposeWarning{}}
	warn := func(rule, target string, index int, message string) {
		report.Warnings = append(report.Warnings, ComposeWarning{Rule: rule, Target: target, Index: index, Message: message})
	}
	services := yamlMap(doc["services"])
	for i, svcName := range slices.Sorted(maps.Keys(services)) {
		svc := yamlMap(services[svcName])
		// An image named by a variable is read by its default, when it has one.
		image := composeVar.ReplaceAllStringFunc(yamlString(svc["image"]), func(v string) string {
			_, fallback, _ := strings.Cut(strings.Trim(v, "${}"), ":-")
			return fallback
		})
		image, _, _ = strings.Cut(image, "@")
		repo, _, _ := strings.Cut(path.Base(image), ":")
		kind := backingImages[strings.ToLower(repo)]
		if kind != "" {
			report.Services = append(report.Services, ComposeService{Name: svcName, Kind: kind})
		}
		if v := yamlString(svc["container_name"]); v != "" && !strings.Contains(v, "$") {
			warn("container_name", svcName, i+1, "container_name is fixed, so a second copy of the stack cannot start; remove it.")
		}
		ports, _ := svc["ports"].([]any)
		if slices.ContainsFunc(ports, fixedHostPort) {
			warn("host_port", svcName, i+1, "a host port is hardcoded; use a variable such as ${DB_PORT:-5432}, or share one stack.")
		}
		if yamlString(svc["network_mode"]) == "host" {
			warn("network_host", svcName, i+1, "network_mode: host puts every copy on the same host ports.")
		}
		if kind == "meilisearch" && !meiliCapped(svc) {
			warn("meilisearch_memory", svcName, i+1, "Meilisearch has no memory cap here; set mem_limit or MEILI_MAX_INDEXING_MEMORY.")
		}
	}
	volumes := yamlMap(doc["volumes"])
	for i, volume := range slices.Sorted(maps.Keys(volumes)) {
		if v := yamlString(yamlMap(volumes[volume])["name"]); v != "" && !strings.Contains(v, "$") {
			warn("volume_name", volume, i+1, "the volume name is fixed, so every copy of the stack writes the same data.")
		}
	}
	return report, nil
}

// fixedHostPort reads both port syntaxes. A variable anywhere in the host port
// leaves it overridable.
func fixedHostPort(entry any) bool {
	host := yamlString(yamlMap(entry)["published"])
	if short, ok := entry.(string); ok {
		short, _, _ = strings.Cut(composeVar.ReplaceAllString(short, "$$"), "/")
		if parts := strings.Split(short, ":"); len(parts) > 1 {
			host = parts[len(parts)-2]
		}
	}
	return composePort.MatchString(host) && host != "0"
}

func meiliCapped(svc map[string]any) bool {
	limits := yamlMap(yamlMap(yamlMap(svc["deploy"])["resources"])["limits"])
	if svc["mem_limit"] != nil || limits["memory"] != nil || yamlMap(svc["environment"])["MEILI_MAX_INDEXING_MEMORY"] != nil {
		return true
	}
	// The cap may also be a list entry or a command argument.
	env, _ := svc["environment"].([]any)
	command, _ := svc["command"].([]any)
	for _, v := range slices.Concat(env, command, []any{svc["command"]}) {
		if s := yamlString(v); strings.HasPrefix(s, "MEILI_MAX_INDEXING_MEMORY") || strings.Contains(s, "--max-indexing-memory") {
			return true
		}
	}
	return false
}

func yamlMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func yamlString(v any) string      { s, _ := v.(string); return s }

// yamlParser reads the YAML that Compose files use: block and flow collections,
// scalars, anchors and merge keys. Anything else is read as a plain string or
// skipped, never refused: these are advisory lints over a file Compose validates.
type yamlParser struct {
	lines   []string
	pos     int
	anchors map[string]any
}

func parseYAML(data string) map[string]any {
	p := &yamlParser{lines: strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n"), anchors: map[string]any{}}
	out := map[string]any{}
	for {
		indent, _, ok := p.peek()
		if !ok {
			return out
		}
		before := p.pos
		maps.Copy(out, yamlMap(p.block(indent)))
		if p.pos == before {
			p.pos++
		}
	}
}

// peek returns the next line that holds content, without its comment.
func (p *yamlParser) peek() (indent int, text string, ok bool) {
	for ; p.pos < len(p.lines); p.pos++ {
		line := stripYAMLComment(p.lines[p.pos])
		text = strings.TrimSpace(line)
		if text != "" && text != "---" && text != "..." {
			return len(line) - len(strings.TrimLeft(line, " ")), text, true
		}
	}
	return 0, "", false
}

// block reads the sequence or mapping whose entries start at indent.
func (p *yamlParser) block(indent int) any {
	var seq []any
	m := map[string]any{}
	for {
		at, text, ok := p.peek()
		if !ok || at != indent {
			break
		}
		if text == "-" || strings.HasPrefix(text, "- ") {
			if len(m) > 0 {
				break
			}
			item := strings.TrimSpace(text[1:])
			if _, _, isMap := cutYAMLKey(item); isMap {
				// "- key: v" opens a mapping indented to the key.
				column := at + len(text) - len(item)
				p.lines[p.pos] = strings.Repeat(" ", column) + item
				seq = append(seq, p.block(column))
				continue
			}
			p.pos++
			seq = append(seq, p.value(item, at, false))
			continue
		}
		key, rest, isMap := cutYAMLKey(text)
		if !isMap || seq != nil {
			break
		}
		p.pos++
		v := p.value(rest, at, true)
		if key != "<<" {
			m[key] = v
			continue
		}
		sources, list := v.([]any)
		if !list {
			sources = []any{v}
		}
		for _, source := range sources {
			for k, merged := range yamlMap(source) {
				if _, set := m[k]; !set {
					m[k] = merged
				}
			}
		}
	}
	if seq != nil {
		return seq
	}
	return m
}

// value reads what follows a key or dash found at indent.
func (p *yamlParser) value(rest string, indent int, inMap bool) any {
	anchor := ""
	if strings.HasPrefix(rest, "&") {
		anchor, rest, _ = strings.Cut(rest[1:], " ")
		rest = strings.TrimSpace(rest)
	}
	var v any
	switch {
	case rest == "":
		// A mapping's sequence may sit at the key's own indentation.
		at, text, ok := p.peek()
		if ok && (at > indent || inMap && at == indent && strings.HasPrefix(text, "-")) {
			v = p.block(at)
		}
	case rest[0] == '*':
		v = p.anchors[rest[1:]]
	case rest[0] == '|' || rest[0] == '>':
		for ; p.pos < len(p.lines); p.pos++ {
			if line := p.lines[p.pos]; strings.TrimSpace(line) != "" && len(line)-len(strings.TrimLeft(line, " ")) <= indent {
				break
			}
		}
		v = ""
	case rest[0] == '[' || rest[0] == '{':
		for splitYAMLFlow(rest) == nil {
			_, text, ok := p.peek()
			if !ok {
				break
			}
			rest += " " + text
			p.pos++
		}
		v = p.flow(rest)
	default:
		v = unquoteYAML(rest)
	}
	// Lines still indented further continue a multi-line scalar.
	for {
		if at, _, ok := p.peek(); !ok || at <= indent {
			break
		}
		p.pos++
	}
	if anchor != "" {
		p.anchors[anchor] = v
	}
	return v
}

func (p *yamlParser) flow(s string) any {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "*"):
		return p.anchors[s[1:]]
	case strings.HasPrefix(s, "["):
		out := []any{}
		for _, part := range splitYAMLFlow(s) {
			out = append(out, p.flow(part))
		}
		return out
	case strings.HasPrefix(s, "{"):
		out := map[string]any{}
		for _, part := range splitYAMLFlow(s) {
			if k, v, ok := cutYAMLKey(part); ok {
				out[k] = p.flow(v)
			}
		}
		return out
	}
	return unquoteYAML(s)
}

// splitYAMLFlow splits a flow collection's entries, or returns nil while its
// closing bracket has not been read.
func splitYAMLFlow(s string) []string {
	parts := []string{}
	depth, start, quote := 0, 1, byte(0)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			if depth--; depth == 0 {
				if last := strings.TrimSpace(s[start:i]); last != "" {
					parts = append(parts, last)
				}
				return parts
			}
		case c == ',' && depth == 1:
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return nil
}

// cutYAMLKey splits "key: value". A colon not followed by a space, as in
// "5432:5432", is part of a scalar.
func cutYAMLKey(s string) (key, value string, ok bool) {
	if s == "" || s[0] == '[' || s[0] == '{' {
		return "", "", false
	}
	from := 0
	if s[0] == '"' || s[0] == '\'' {
		end := strings.IndexByte(s[1:], s[0])
		if end < 0 {
			return "", "", false
		}
		from = end + 2
	}
	for i := from; i < len(s); i++ {
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ') {
			return unquoteYAML(strings.TrimSpace(s[:i])), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

func unquoteYAML(s string) string {
	if len(s) > 1 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

func stripYAMLComment(line string) string {
	quote := byte(0)
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		// A quote opens a string only where a value can start, not in "it's".
		case (c == '"' || c == '\'') && (i == 0 || strings.IndexByte(" \t[{,", line[i-1]) >= 0):
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return line[:i]
		}
	}
	return line
}
