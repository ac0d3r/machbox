package vz

import (
	"os"
	"os/exec"
	"strconv"

	"github.com/sirupsen/logrus"
)

// keepAwake keeps the Mac from idle-sleeping, which would pause the guest,
// until the returned func is called or machbox exits.
func keepAwake() func() {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())) // #nosec G204 -- fixed command, our pid
	if err := cmd.Start(); err != nil {
		logrus.Warnf("keep the host awake: %v", err)
		return func() {}
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}
