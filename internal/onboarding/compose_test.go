package onboarding

import (
	"path/filepath"
	"slices"
	"testing"
)

// Intent (ARBO-161 part 8, "Compose lints"): inspect and doctor --parallel name
// the backing services and the settings two copies of a stack collide on:
// container_name, hardcoded host ports, fixed volume names, network_mode: host
// and an uncapped Meilisearch. A value a variable can change is not reported.
func TestLintComposeFixture(t *testing.T) {
	report, err := LintCompose(filepath.Join("..", "..", "testdata", "fixtures", "compose-stack"))
	if err != nil {
		t.Fatal(err)
	}
	var kinds, warnings []string
	for _, s := range report.Services {
		kinds = append(kinds, s.Name+"="+s.Kind)
	}
	for _, w := range report.Warnings {
		warnings = append(warnings, w.Rule+":"+w.Target)
	}
	wantKinds := []string{"pgsql=postgres", "redis=redis", "search=meilisearch", "search-capped=meilisearch", "storage=minio"}
	wantWarnings := []string{"container_name:pgsql", "host_port:pgsql", "network_host:redis", "host_port:search", "meilisearch_memory:search", "volume_name:pgdata"}
	if report.File != "compose.yaml" || !slices.Equal(kinds, wantKinds) || !slices.Equal(warnings, wantWarnings) {
		t.Fatalf("%s\n services %v\n warnings %v", report.File, kinds, warnings)
	}
}
