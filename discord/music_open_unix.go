//go:build unix

package discord

import (
	"os"
	"path/filepath"
	"syscall"
)

func openLibraryFile(dir, name string) (*os.File, error) {
	// The name is one component under the configured library. No-follow
	// rejects symlinks at open; nonblocking prevents a replaced FIFO from hanging.
	return os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
