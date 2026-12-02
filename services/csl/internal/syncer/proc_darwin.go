//go:build darwin

package syncer

import (
	"time"

	"golang.org/x/sys/unix"
)

// szomb is the p_stat of a process that exited and waits to be reaped
// (SZOMB in <sys/proc.h>).
const szomb = 5

// lookupProcess asks the kernel for pid's name, state and start. The kernel
// records the start as the wall-clock time of the fork, the same clock a
// file's mtime is in.
func lookupProcess(pid int) (processInfo, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return processInfo{}, false
	}
	return processInfo{
		name:    unix.ByteSliceToString(kp.Proc.P_comm[:]),
		zombie:  kp.Proc.P_stat == szomb,
		started: time.Unix(kp.Proc.P_starttime.Unix()),
	}, true
}
