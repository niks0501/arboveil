package supervisor

import (
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

func TestPrimaryHMRServiceIsAlphabeticallyFirst(t *testing.T) {
	cfg := &config.Config{Services: map[string]config.ServiceConfig{
		"web": {HMR: true}, "app": {HMR: true}, "api": {}, "zeta": {HMR: true},
	}}
	for i := 0; i < 50; i++ {
		if got := primaryHMRService(cfg); got != "app" {
			t.Fatalf("got %q, want app", got)
		}
	}
	if got := primaryHMRService(&config.Config{Services: map[string]config.ServiceConfig{"a": {}}}); got != "" {
		t.Fatalf("no HMR: got %q", got)
	}
	if got := primaryHMRService(nil); got != "" {
		t.Fatalf("nil: got %q", got)
	}
}
