package job

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/guest-agent/server"
	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/baseline"
	"github.com/ac0d3r/machbox/internal/plugin"

	"golang.org/x/sys/unix"
)

const testManifest = `
manifest_version: 1
name: demo
version: 0.1.0
requires: {os: macos}
workflows:
  analyze:
    inputs:
      sample: { type: file, required: true }
      label:  { default: none }
    steps:
      - id: static
        run: [tools/static, "${{ output }}", "${{ inputs.sample }}", "${{ inputs.label }}"]
        output: static.json
      - id: dynamic
        run: [tools/dynamic, "${{ output }}"]
        output: dynamic.jsonl
        continue_on_error: true
      - id: slow
        run: [sh, -c, "echo slow; sleep 30"]
        timeout: 1s
        continue_on_error: true
      - id: report
        when: always
        run: [sh, -c, 'cat "$1" "$2" > "$0"', "${{ output }}", "${{ steps.static.output }}", "${{ steps.dynamic.output }}"]
        output: out/report.json
      - id: missing
        run: [sh, -c, "echo no output written"]
        output: missing.json
      - id: after
        run: [sh, -c, "echo should not run"]
      - id: cleanup
        when: failure
        run: [sh, -c, 'echo cleanup in $PWD after $0 $1', "${{ steps.dynamic.status }}", "${{ steps.after.status }}"]
`

var testTools = map[string]string{
	// Inputs are read-only, as on the guest's share.
	"static": `#!/bin/sh
echo "static on $2 ($3)"
if (echo tampered >> "$2") 2>/dev/null; then echo "input is writable" >&2; exit 1; fi
printf '{"name":"%s"}\n' "$(basename "$2")" > "$1"
`,
	"dynamic": `#!/bin/sh
echo dynamic
echo '{"partial":true}' > "$1"
exit 2
`,
}

func TestExecuteWorkflow(t *testing.T) {
	pluginDir := t.TempDir()
	writeFile(t, filepath.Join(pluginDir, plugin.ManifestName), testManifest, 0o644)
	for name, script := range testTools {
		writeFile(t, filepath.Join(pluginDir, "tools", name), script, 0o755)
	}
	sample := filepath.Join(t.TempDir(), "Sample.bin")
	writeFile(t, sample, "MZ", 0o444)

	j, wd, err := runLocal(t, pluginDir, "analyze", []string{sample})
	if err == nil || !strings.Contains(err.Error(), "step missing") {
		t.Fatalf("execute error = %v, want failure of step missing", err)
	}

	want := map[string]Status{
		"static":  StatusSucceeded,
		"dynamic": StatusFailed,
		"slow":    StatusTimedOut,
		"report":  StatusSucceeded,
		"missing": StatusFailed,
		"after":   StatusSkipped,
		"cleanup": StatusSucceeded,
	}
	for _, s := range j.Steps {
		if s.Status != want[s.ID] {
			t.Errorf("step %s: status %s, want %s (error: %s)", s.ID, s.Status, want[s.ID], s.Error)
		}
	}

	// Outputs, including the partial one of a failed step, are collected.
	assertFile(t, filepath.Join(j.Dir, "outputs", "static.json"), `{"name":"Sample.bin"}`+"\n")
	if _, err := unix.Getxattr(filepath.Join(j.Dir, "outputs", "static.json"), "com.apple.quarantine", nil); err != nil {
		t.Errorf("output not quarantined: %v", err)
	}
	assertFile(t, filepath.Join(j.Dir, "outputs", "dynamic.jsonl"), `{"partial":true}`+"\n")
	assertFile(t, filepath.Join(j.Dir, "outputs", "out", "report.json"),
		`{"name":"Sample.bin"}`+"\n"+`{"partial":true}`+"\n")
	assertFile(t, filepath.Join(j.Dir, "logs", "static.log"), "static on "+filepath.Join(wd.SharePath, "inputs", "sample", "Sample.bin")+" (none)\n")
	if _, err := os.Stat(filepath.Join(wd.WorkPath, "inputs")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("inputs copied into the workdir: %v", err)
	}
	assertFile(t, filepath.Join(j.Dir, "logs", "slow.log"), "slow\n")
	assertFile(t, filepath.Join(j.Dir, "logs", "cleanup.log"), "cleanup in "+wd.WorkPath+" after failed skipped\n")
	if _, err := os.Stat(filepath.Join(j.Dir, "logs", "after.log")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("skipped step has a log: %v", err)
	}
	if got, _ := os.ReadFile(sample); string(got) != "MZ" {
		t.Errorf("host sample modified: %q", got)
	}

	data, err := os.ReadFile(filepath.Join(j.Dir, recordName))
	if err != nil {
		t.Fatal(err)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Status != StatusFailed || rec.Inputs["sample"] != sample || rec.Steps[0].Output != "outputs/static.json" {
		t.Errorf("record = %+v", rec)
	}
}

func TestPullOutputSizeLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a file larger than MaxOutputSize")
	}
	work := t.TempDir()
	f, err := os.Create(filepath.Join(work, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxOutputSize + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	j := &Job{Dir: t.TempDir()}
	if _, err := j.pullOutput(context.Background(), startAgent(t), agent.WorkDir{WorkPath: work}, "big"); err == nil {
		t.Fatal("oversized output accepted")
	}
	if entries, _ := os.ReadDir(filepath.Join(j.Dir, outputsDir)); len(entries) != 0 {
		t.Errorf("partial output left behind: %v", entries)
	}
}

// runLocal runs a workflow against a guest agent serving on loopback: its
// tasks run on this machine, and share and workdir are plain directories.
func runLocal(t *testing.T, pluginDir, workflow string, args []string) (*Job, agent.WorkDir, error) {
	t.Helper()
	p, err := plugin.Load(pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	wf, err := p.Workflow(workflow)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := wf.ParseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	j, err := create(filepath.Join(t.TempDir(), "job"), p, wf, inputs, &baseline.Baseline{UUID: "u", Name: "b"})
	if err != nil {
		t.Fatal(err)
	}

	wd := agent.WorkDir{SharePath: t.TempDir(), WorkPath: filepath.Join(t.TempDir(), "work")}
	if err := os.Mkdir(wd.WorkPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := j.share(func(hostPath, name string) error {
		dst := filepath.Join(wd.SharePath, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		return exec.Command("cp", "-R", hostPath, dst).Run()
	}); err != nil {
		t.Fatal(err)
	}
	// The guest mounts the share read-only.
	if err := exec.Command("chmod", "-R", "a-w", wd.SharePath).Run(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", wd.SharePath).Run() })

	err = j.execute(context.Background(), startAgent(t), wd, nil)
	j.finish(err)
	return j, wd, err
}

func startAgent(t *testing.T) *agent.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &server.Server{Info: func() (agent.GuestInfo, error) { return agent.GuestInfo{}, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	c := agent.NewClient(func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	})
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return c
}

func writeFile(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func assertFile(t *testing.T, name, want string) {
	t.Helper()
	got, err := os.ReadFile(name)
	if err != nil {
		t.Error(err)
		return
	}
	if string(got) != want {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

// interruptedGuest is a guest whose run is cancelled during a step.
type interruptedGuest struct {
	Guest
	cancel context.CancelFunc
}

func (g interruptedGuest) CopyTask(ctx context.Context, _ *agent.Task, _ io.Writer) error {
	g.cancel()
	return ctx.Err()
}

func TestInterruptedLastStepFailsJob(t *testing.T) {
	p, err := plugin.Parse([]byte(`manifest_version: 1
name: demo
requires: {os: macos}
workflows:
  w:
    steps: [{id: a, run: [x], continue_on_error: true}]
`))
	if err != nil {
		t.Fatal(err)
	}
	j, err := create(filepath.Join(t.TempDir(), "job"), p, p.Workflows["w"], nil, &baseline.Baseline{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = j.execute(ctx, interruptedGuest{cancel: cancel}, agent.WorkDir{}, nil)
	j.finish(err)
	if !errors.Is(err, context.Canceled) || j.Status != StatusFailed {
		t.Errorf("err = %v, status = %s; want context.Canceled, failed", err, j.Status)
	}
}
