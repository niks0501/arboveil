//go:build windows

package supervisor

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	cb, pageFaultCount                            uint32
	peakWorkingSetSize, workingSetSize            uintptr
	quotaPeakPagedPoolUsage, quotaPagedPoolUsage  uintptr
	quotaPeakNonPagedPoolUsage, quotaNonPagedPool uintptr
	pagefileUsage, peakPagefileUsage              uintptr
}

// jobsMemory sums the working set of every process in each job.
func jobsMemory(jobs map[string]*WorktreeJob) map[string]uint64 {
	out := make(map[string]uint64, len(jobs))
	for key, job := range jobs {
		job.mu.Lock()
		var pids []uint32
		if !job.closed {
			pids, _ = listJob(job.handle)
		}
		job.mu.Unlock()
		for _, pid := range pids {
			h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
			if err != nil {
				continue // ended since the listing
			}
			var c processMemoryCounters
			c.cb = uint32(unsafe.Sizeof(c))
			if ok, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.cb)); ok != 0 {
				out[key] += uint64(c.workingSetSize)
			}
			_ = windows.CloseHandle(h)
		}
	}
	return out
}
