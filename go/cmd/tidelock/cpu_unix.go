//go:build darwin || linux

package main

import "syscall"

func cpuTimeNS() int64 {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	return usage.Utime.Sec*1_000_000_000 + int64(usage.Utime.Usec)*1_000 +
		usage.Stime.Sec*1_000_000_000 + int64(usage.Stime.Usec)*1_000
}
