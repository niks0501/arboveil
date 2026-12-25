package config

import (
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
)

// Intent: the guarded copy_files ask - a pattern or entry that could reach
// outside the repository or node_modules is refused when the config loads.
func TestValidateCopyPatternsAndMutableEntries(t *testing.T) {
	cases := []struct {
		name, copyFile, entry, code string
	}{
		{name: "patterns and entries", copyFile: "certs/*.pem", entry: "@acme/schema"},
		{name: "negation", copyFile: "!certs/ca.pem", entry: ".prisma"},
		{name: "parent", copyFile: "../secrets", code: "CONFIG_INVALID_COPY_PATTERN"},
		{name: "negated parent", copyFile: "!a/../../b", code: "CONFIG_INVALID_COPY_PATTERN"},
		{name: "backslash", copyFile: `certs\dev.pem`, code: "CONFIG_INVALID_COPY_PATTERN"},
		{name: "empty", copyFile: " ", code: "CONFIG_INVALID_COPY_PATTERN"},
		{name: "entry escapes", entry: "../x", code: "CONFIG_INVALID_MUTABLE_ENTRY"},
		{name: "entry nests", entry: "pkg/dist", code: "CONFIG_INVALID_MUTABLE_ENTRY"},
		{name: "entry nests in a scope", entry: "@acme/schema/dist", code: "CONFIG_INVALID_MUTABLE_ENTRY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{}
			cfg.ApplyDefaults("demo")
			if tc.copyFile != "" {
				cfg.Env.CopyFiles = []string{tc.copyFile}
			}
			if tc.entry != "" {
				cfg.Deps.MutableEntries = []string{tc.entry}
			}
			err := cfg.Validate()
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || aperr.From(err).Code != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
}
