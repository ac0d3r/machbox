// Package agent is how the host talks to the guest agent: the protocol both
// ends share, and the host's client. The other end is guest-agent/server.
package agent

// DefaultVsockPort is the virtio-vsock port the guest agent listens on.
// Host dials the same port via Virtualization.framework.
const DefaultVsockPort uint32 = 12345

// ShareTag is the virtiofs tag of the host directory shared with the guest.
const ShareTag = "machbox"

// HTTP API served by the guest agent over vsock.
const (
	PathInfo       = "/v1/info"
	PathCheck      = "/v1/check"
	PathWorkDir    = "/v1/workdir"
	PathExec       = "/v1/exec"
	PathExecStream = "/v1/exec/stream"
	PathFiles      = "/v1/files"

	// MaxBody caps a JSON body either side reads.
	MaxBody = 1 << 20

	// Trailers sent after the stdout body of a streaming task.
	TrailerTaskError    = "X-Task-Error"
	TrailerTaskTimedOut = "X-Task-Timed-Out"
)

// GuestInfo describes the guest; returned by GET /v1/info.
type GuestInfo struct {
	Hostname     string `json:"hostname"`
	Username     string `json:"username"`
	OSName       string `json:"os_name"`
	OSVersion    string `json:"os_version"`
	BuildVersion string `json:"build_version"`
	// AgentVersion is the guest agent revision used for host compatibility checks.
	AgentVersion string `json:"agent_version"`
	SIPDisabled  bool   `json:"sip_disabled"`
	// ConsoleUser is the user logged in at the console once their desktop
	// (Finder) is up; empty at the login window. Read on every request.
	ConsoleUser string `json:"console_user,omitempty"`
	// IPs are the guest's IPv4 addresses, loopback and link-local left
	// out; none without a network. Read on every request: DHCP may finish
	// after the agent starts.
	IPs []string `json:"ips,omitempty"`
}

// WorkDir tells the guest where to store files and run tasks.
type WorkDir struct {
	SharePath string `json:"share_path"`
	WorkPath  string `json:"work_path"`
}

// Task describes a command to execute inside the guest.
type Task struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	WorkDir string   `json:"work_dir,omitempty"`
	Timeout int      `json:"timeout,omitempty"` // seconds; default 60
	// Env (KEY=VALUE) is added to the agent's environment. A PATH here is
	// also where a Command without a slash is looked up.
	Env []string `json:"env,omitempty"`
	// CombinedOutput sends stderr to the same stream as stdout.
	CombinedOutput bool `json:"combined_output,omitempty"`
}

// TaskResult is returned for a finished non-streaming Task. A task that ran
// but failed (non-zero exit, timeout) is OK=false with Error set; protocol
// errors are reported as HTTP errors instead.
type TaskResult struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Output string `json:"output,omitempty"`
}

// APIError is the body of a failed request.
type APIError struct {
	Error string `json:"error"`
}
