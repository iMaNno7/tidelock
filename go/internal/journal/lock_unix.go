//go:build darwin || linux

package journal

import (
	"fmt"
	"os"
	"syscall"
)

func lockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
		return ErrLocked
	}
	if err != nil {
		return fmt.Errorf("journal: lock: %w", err)
	}
	return nil
}
