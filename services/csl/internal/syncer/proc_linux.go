//go:build linux

package syncer

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
)

// lookupProcess reads pid's name and state from /proc/<pid>/stat, which
// reads "pid (name) state ...". The name may hold spaces and parentheses, so
// it ends at the last ")". The start stays zero: Linux gives it in clock
// ticks since boot, and turning that into the wall-clock time a file's mtime
// is in takes the tick rate and a boot time that drifts with the clock, too
// loose to decide on.
func lookupProcess(pid int) (processInfo, bool) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return processInfo{}, false
	}
	start := bytes.IndexByte(data, '(')
	end := bytes.LastIndexByte(data, ')')
	if start < 0 || end < start || end+2 >= len(data) {
		return processInfo{}, false
	}
	state := data[end+2]
	return processInfo{
		name:   string(data[start+1 : end]),
		zombie: state == 'Z' || state == 'X',
	}, true
}
