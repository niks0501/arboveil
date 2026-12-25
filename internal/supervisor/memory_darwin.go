package supervisor

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// jobsMemory sums the resident set of every process in each job's process
// groups, from one ps for all of them.
func jobsMemory(jobs map[string]*WorktreeJob) map[string]uint64 {
	out := make(map[string]uint64, len(jobs))
	owner := groupOwners(jobs)
	if len(owner) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pgid=,rss=").Output()
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pgid, _ := strconv.Atoi(fields[0])
		if key, ok := owner[pgid]; ok {
			kib, _ := strconv.ParseUint(fields[1], 10, 64)
			out[key] += kib << 10
		}
	}
	return out
}
