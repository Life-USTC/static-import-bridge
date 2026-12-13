//go:build !linux || arm

package snapshot

import (
	"io"
	"os"
)

// Go does not expose syscall.SyncFileRange on these targets.
func artifactWriter(file *os.File) io.Writer { return file }
