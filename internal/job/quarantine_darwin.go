package job

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// markUntrusted quarantines path, a file that came from a guest, like a
// download, so macOS checks it before it is opened or run.
func markUntrusted(path string) error {
	quarantine := fmt.Sprintf("0081;%08x;machbox;", time.Now().Unix())
	return unix.Setxattr(path, "com.apple.quarantine", []byte(quarantine), 0)
}
