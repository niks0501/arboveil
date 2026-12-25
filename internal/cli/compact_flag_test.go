package cli

import (
	"slices"
	"testing"
)

// Intent: the global --compact (-c) flag never takes a flag from the command
// exec runs, which needs no "--".
func TestCompactFlagLeavesExecCommandItsOwnC(t *testing.T) {
	for _, tc := range []struct {
		args, rest []string
		compact    bool
	}{
		{[]string{"logs", "-c"}, nil, true},
		{[]string{"-c", "exec", "sh", "-c", "true"}, []string{"sh", "-c", "true"}, true},
		{[]string{"exec", "sh", "-c", "true"}, []string{"sh", "-c", "true"}, false},
		{[]string{"exec", "--service", "api", "node", "--compact"}, []string{"--service", "api", "node", "--compact"}, false},
		{[]string{"exec", "--service", "api", "-c", "node"}, []string{"--service", "api", "node"}, true},
	} {
		r := &Runner{}
		_, rest, err := r.extractGlobalFlags(tc.args)
		if err != nil || !slices.Equal(rest, tc.rest) || r.Compact != tc.compact {
			t.Errorf("%q: rest %q compact %v err %v", tc.args, rest, r.Compact, err)
		}
	}
}
