# AGENTS.md

machbox runs plugin workflows in disposable macOS and Linux guests on Apple's
Virtualization.framework. `docs/architecture.md` describes how it works; read
it before changing runs, the guest agent or the network, and `docs/plugins.md`
before changing the plugin contract.

## Build and test

- The Makefile is the source of truth. A full build also builds the guest
  agent and its disk image, which the binary embeds, and signs the binary
  with the entitlements it needs.
- Go tests and lint run without the guest image; give the embed directory a
  placeholder first, as CI does (see `.github/workflows/`). CI is
  path-filtered and runs on Linux, as macOS runners can be hours away: it skips
  the tests that need a Mac (`guest-agent/macos` and, in `internal`,
  `baseline`, `guest/linux`, `guest/macos`, `job`, `run`). Run lint and
  `go test -race ./...` on a Mac before a merge.
- Changes that only a real guest shows (boot, the agent, the gateway, attach)
  need a run against a baseline: the demo plugins in `testdata/` have workflows
  for that.

- Code about VMs on the Mac goes in `internal/platform/vz`; other code that
  only works on a Mac host goes next to its one user, in a `_darwin.go` file.
  Code specific to a guest system goes in `internal/guest/<system>` (host side)
  or `guest-agent/<system>` (in the guest). What only runs in the guest stays in
  `guest-agent`; `internal/agent` is the protocol and the host's client.
  Elsewhere, use `platform.Machine` and `Baseline.Guest`.

## Trust boundaries: keep these invariants

- **The guest is hostile.** Once a sample runs it controls the guest, agent
  included. The host trusts nothing it sends to be small, timely or
  well-formed: it enforces timeouts itself, caps everything it reads, and
  strips control characters from guest text before storing or printing it.
  Guest values that reach a command line are validated first.
- **The guest never writes to the host.** Host files reach it through a
  read-only share; results come back only by the host pulling them, inside the
  job directory. Every run works on a copy-on-write snapshot; the baseline is
  never modified.
- **The agent runs anything as root**, so it must stay reachable from the host
  only. Apart from it, nothing privileged stays in a baseline: setup runs once
  and exits.
- **The gateway decides what the guest reaches.** Every guest frame is checked
  before the network stack, which would dial anything; the host itself
  (loopback and its own addresses) is never reachable, under any policy. With
  no egress, DNS must not reach the host's resolver. A new service on the
  gateway must be opened explicitly, for that service only. Proxies dial
  public addresses only, unless the user passes `--allow-local-proxy`.
- **Secrets stay on the host.** A proxy puts the key in on the host and
  connects only to its configured upstream; never log keys or query strings.
- **Plugins are code the user chose to run in a guest, not on the host.** A
  manifest can choose what the guest reaches and which host variables the
  proxies use; it must never get to run anything on the host or write outside
  the job and plugin directories. The one exception is an `http` service's
  script, in `internal/script` only: an interpreter without I/O, new for each
  request, with limits on time, memory and output. Give scripts no network,
  processes, writes, environment, or files chosen by a request.

## Compatibility

- Host and guest agent share a version: bump it on any incompatible API
  change (baselines then need `machbox vm setup`). Behaviour changes inside the
  agent that keep the API do not bump it, but still reach users only after
  setup.
- The plugin contract has its own version. Keep `docs/plugins.md` and the
  JSON schema in `docs/` in step with the parser; nothing checks them.

## Conventions

- Conventional commits; work on a branch, PRs merged with a merge commit.
- Docs describe current behaviour: update them in the same change.
