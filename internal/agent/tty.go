package agent

import (
	"encoding/binary"
	"fmt"
	"io"
	"regexp"
)

const (
	PathTTY = "/v1/tty"
	// UpgradeTTY is the protocol POST /v1/tty switches the connection to:
	// frames (see WriteFrame) both ways.
	UpgradeTTY = "machbox-tty"

	// MaxFrame caps a frame's payload. Both sides refuse a larger one: the
	// host must not trust the guest to send small frames.
	MaxFrame = 64 << 10
)

// Frame types. Host to guest: FrameData (keyboard input), FrameResize.
// Guest to host: FrameData (terminal output), then one FrameExit as the
// last frame.
const (
	FrameData   byte = 0
	FrameResize byte = 1 // rows, cols: two big-endian uint16
	FrameExit   byte = 2 // exit status: big-endian int32; -1 if it did not run
)

// userNameRe is a short user name, as macOS and Linux allow.
var userNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,254}$`)

// ValidUserName reports whether name is a short user name. A name the
// guest reports is checked with it on both sides before it is used.
func ValidUserName(name string) bool {
	return userNameRe.MatchString(name)
}

// TTYRequest asks the agent to run a command as a user on a new terminal.
type TTYRequest struct {
	// User runs the command, with their groups, HOME, SHELL and the rest of
	// a login's environment.
	User    string   `json:"user"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	WorkDir string   `json:"work_dir,omitempty"`
	// Env (KEY=VALUE) is added to the login environment; TERM, LANG and
	// LC_* come from the host's terminal this way.
	Env  []string `json:"env,omitempty"`
	Rows uint16   `json:"rows"`
	Cols uint16   `json:"cols"`
}

// WriteFrame writes one frame: its type, its payload's length as a
// big-endian uint32, and the payload.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame of %d bytes exceeds %d", len(payload), MaxFrame)
	}
	hdr := [5]byte{typ}
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload))) // #nosec G115 -- bounded by MaxFrame
	if _, err := w.Write(append(hdr[:], payload...)); err != nil {
		return err
	}
	return nil
}

// ReadFrame reads one frame written by WriteFrame into buf, which must hold
// MaxFrame bytes, and returns its type and payload (a slice of buf).
func ReadFrame(r io.Reader, buf []byte) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame || int(n) > len(buf) {
		return 0, nil, fmt.Errorf("frame of %d bytes exceeds %d", n, MaxFrame)
	}
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf[:n], nil
}

// ResizePayload encodes a FrameResize payload.
func ResizePayload(rows, cols uint16) []byte {
	var p [4]byte
	binary.BigEndian.PutUint16(p[:2], rows)
	binary.BigEndian.PutUint16(p[2:], cols)
	return p[:]
}

// ExitStatus decodes a FrameExit payload.
func ExitStatus(p []byte) (int, error) {
	if len(p) != 4 {
		return 0, fmt.Errorf("exit frame of %d bytes, want 4", len(p))
	}
	return int(int32(binary.BigEndian.Uint32(p))), nil // #nosec G115 -- an int32 on the wire
}

// ExitPayload encodes a FrameExit payload.
func ExitPayload(code int) []byte {
	var p [4]byte
	binary.BigEndian.PutUint32(p[:], uint32(int32(code))) // #nosec G115 -- exit statuses fit
	return p[:]
}
