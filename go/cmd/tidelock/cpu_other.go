//go:build !darwin && !linux

package main

func cpuTimeNS() int64 { return 0 }
