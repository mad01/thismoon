//go:build !darwin && !linux

package syncer

// lookupProcess knows nothing of a process on this system.
func lookupProcess(int) (processInfo, bool) {
	return processInfo{}, false
}
