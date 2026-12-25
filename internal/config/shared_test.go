package config

import (
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
)

// Intent (ARBO-161 part 8, "opt-in [shared_services.<name>] with tcp:// or
// http:// readiness probes"): any other probe is refused when the file is read.
func TestSharedServiceProbes(t *testing.T) {
	for probe, ok := range map[string]bool{
		"tcp://127.0.0.1:5432": true, "tcp://[::1]:6379": true, "http://localhost:7700/health": true,
		"": false, "tcp://127.0.0.1": false, "https://localhost:9200": false, "regex:ready": false, "localhost:5432": false, "http:///health": false,
	} {
		c := &Config{SharedServices: map[string]SharedServiceConfig{"db": {Ready: probe}}}
		c.ApplyDefaults("shop")
		err := c.Validate()
		if (err == nil) != ok || err != nil && aperr.From(err).Code != "CONFIG_INVALID_SHARED_SERVICE" {
			t.Errorf("ready = %q: %v", probe, err)
		}
	}
}
