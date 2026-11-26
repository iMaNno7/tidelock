//go:build !darwin && !linux && !windows

package journal

import (
	"errors"
	"os"
)

func lockFile(_ *os.File) error {
	return errors.New("journal: exclusive locking is supported on Linux, macOS, and Windows only")
}
