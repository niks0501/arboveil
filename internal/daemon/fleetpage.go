package daemon

import (
	"context"

	"github.com/niks0501/arboveil/internal/proxy"
)

// Fleet implements proxy.FleetSource. It reads cached Git state and refreshes
// it after the page is sent; only a checkout never read is waited for.
func (d *Daemon) Fleet(ctx context.Context) (map[string]proxy.FleetInfo, func()) {
	records, err := d.store.ListWorktrees("")
	if err != nil {
		return nil, nil
	}
	items := make([]Item, len(records))
	var stale []func()
	for i, rec := range records {
		items[i] = Item{WorktreeRecord: rec}
		check := d.checkGit(ctx, &items[i], false)
		if check != nil && items[i].Checked.IsZero() {
			check()
			check = d.checkGit(ctx, &items[i], false)
		}
		if check != nil {
			stale = append(stale, check)
		}
	}
	findOverlaps(items, false)
	memory := d.supMgr.Memory()
	rows := make(map[string]proxy.FleetInfo, len(items))
	for _, it := range items {
		info := proxy.FleetInfo{Branch: it.Branch, GitKnown: !it.Checked.IsZero(), Dirty: it.Dirty,
			HasBase: it.Base != "", Ahead: it.Ahead, Behind: it.Behind,
			Unread: d.sinkMgr.Unread(it.WorktreePath), Memory: memory[it.WorktreePath]}
		for _, o := range it.Overlaps {
			info.Overlaps = append(info.Overlaps, o.Slug)
		}
		rows[it.WorktreePath] = info
	}
	if len(stale) == 0 {
		return rows, nil
	}
	return rows, func() {
		for _, check := range stale {
			check()
		}
	}
}

// ViewLogs implements proxy.FleetSource.
func (d *Daemon) ViewLogs(worktreeKey string, limit int) []proxy.ViewLine {
	var out []proxy.ViewLine
	for _, l := range d.supMgr.Logs(worktreeKey, "", limit, false) {
		out = append(out, proxy.ViewLine{Time: l.Timestamp, Service: l.Service, Stream: l.Stream, Line: d.masker.Scrub(l.Line), Exited: l.Exited})
	}
	return out
}
