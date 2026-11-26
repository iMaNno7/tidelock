//go:build windows

package journal

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func lockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	result, _, callErr := lockFileEx.Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	runtime.KeepAlive(&overlapped)
	if result == 0 {
		if callErr == syscall.Errno(33) {
			return ErrLocked
		}
		return fmt.Errorf("journal: lock: %w", callErr)
	}
	return nil
}
