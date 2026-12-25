package supervisor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// jobsMemory sums the resident set of every process in each job's process
// groups, from one pass over /proc.
func jobsMemory(jobs map[string]*WorktreeJob) map[string]uint64 {
	out := make(map[string]uint64, len(jobs))
	owner := groupOwners(jobs)
	if len(owner) == 0 {
		return out
	}
	found, err := listProcesses()
	if err != nil {
		return out
	}
	page := uint64(os.Getpagesize())
	for _, p := range found {
		key, ok := owner[p.pgid]
		if !ok {
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", p.pid))
		if err != nil {
			continue
		}
		if fields := strings.Fields(string(raw)); len(fields) > 1 {
			pages, _ := strconv.ParseUint(fields[1], 10, 64)
			out[key] += pages * page
		}
	}
	return out
}
