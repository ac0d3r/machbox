# Architecture

machbox runs macOS guests on Apple's `Virtualization.framework`. The core does four things:

- **[Baselines](#baselines)**: import a VirtualBuddy VM once, keep it in machbox's own bundle format.
- **[Runs](#runs)**: every boot works on an APFS copy-on-write snapshot plus a read-only share, discarded afterwards.
- **[Guest agent](#guest-agent)**: an HTTP API inside the guest, reached over virtio-vsock, that runs host-issued tasks and terminal sessions.
- **[Network](#network)**: none by default; `--network gateway` goes through a host gateway that enforces an egress policy.

[Plugins and jobs](#plugins-and-jobs) build on them: a job runs one plugin workflow in one run. The modules, and what crosses the line between host and guest:

```mermaid
flowchart LR
    subgraph Host["Host · trusted"]
        direction TB
        CLI["CLI<br>cmd"]
        Job["jobs<br>internal/job"]
        Run["runs and boot<br>internal/run · internal/guest/macos · internal/platform/vz"]
        GW["network gateway<br>internal/gateway"]
        Store[("~/.machbox<br>vms · runs · jobs · plugins")]
    end
    subgraph Guest["Guest VM · hostile once a sample runs"]
        Agent["guest agent<br>machbox-guest"]
        Task["steps · attach sessions"]
    end
    Net(("Internet / LAN<br>AI upstream"))

    CLI --> Job
    Job -->|boot| Run
    Run -->|snapshot, share| Store
    Job -->|job.json, logs, outputs| Store
    Run -->|disk, virtiofs, vsock, virtio-net| Guest
    Run -->|starts, gateway network only| GW
    Job <-->|HTTP and tty over vsock| Agent
    Agent --> Task
    Guest <-->|frames| GW
    GW -->|egress policy, proxies| Net
```

## Baselines

A baseline is made once and then only cloned. `vm import` runs setup right after cloning; `vm setup` runs it again later:

```mermaid
flowchart LR
    VB[".vbvm<br>VirtualBuddy"] -->|vm import: clone boot files| B["vms/UUID/"]
    B -->|setup: GUI boot, guest.dmg, nat| S["Machbox Setup<br>installs agent, auto-login"]
    S -->|ready check passes| R["baseline.json<br>OS + features"]
    R -->|each run: CoW snapshot| Run["disposable run"]
```

`machbox vm import <path.vbvm> <name>` reads the VirtualBuddy bundle once (`.vbdata/Config.plist`), then APFS-clones only the files machbox boots from into `~/.machbox/vms/<uuid>/`:

```
AuxiliaryStorage  HardwareModel  MachineIdentifier
Disk.img          config.json    # {"version":1,"cpu_count":…,"memory_size":…}
```

Once setup succeeds, `baseline.json` next to them records the baseline: name, guest OS, agent version and features. A directory without one, an import in progress or an interrupted one, is not a baseline. Record writes take a lock (`vms/.records.lock`) so names stay unique.

`vm duplicate` clones a baseline the same way, keeping its machine identity.

Commands coordinate through a `flock` on the baseline directory. `vm import` and `vm setup` hold it exclusively until the record is saved, and `vm remove` while it deletes; copying it (a run's snapshot, `vm duplicate`) holds it shared, only while copying. So copies go on together, but never of a baseline mid-write or mid-removal. Nothing waits: a command that finds a conflicting lock fails at once, since setup can take an hour.

Booting never reads VirtualBuddy metadata again.

Import and `vm setup` boot the baseline with a GUI, `nat` networking and `guest.dmg` attached. The user runs Machbox Setup from it. Until the window closes, the host has the agent check the guest every few seconds (`GET /v1/check`); the baseline is ready once a compatible [agent](#guest-agent) answers with automatic login on. The DMG is embedded in the binary and extracted to `data/guest-<sha256[:12]>.dmg` only when needed, atomically and read-only.

When the window closes, the host records the guest's OS version and the baseline's **features** from the last ready check: `agent`, `autologin`, and whichever of `rosetta`, `clt`, `full-disk-access` are in place, plus `sip-disabled` when SIP is off (`agent.Features`). Only import and setup change a baseline, so the record stays accurate. Plugins that need SIP off require `sip: disabled`, plugins that need tools require `features`, and baselines are chosen by those records before boot; after boot, SIP is confirmed against the live guest.

## Runs

A run (`internal/run.Run`) owns one directory, `~/.machbox/runs/run-*/`:

| Path | Purpose |
|------|---------|
| `vm/` | clones of the baseline's files, bootable by themselves; the baseline itself is never modified |
| `share/` | host files exposed to the guest read-only via virtiofs (`agent.ShareTag`) |
| `.lock` | exclusive `flock` held for the run's lifetime |

`Close` removes the directory. Runs whose owner died (lock acquirable) are swept by the next `run.New`.

A job boots its run like this (`Run.Boot`); the VM is stopped at once when the steps are done, also with `--gui`, since the snapshot is discarded anyway:

```mermaid
sequenceDiagram
    participant J as job (internal/job)
    participant R as run (internal/run)
    participant G as gateway
    participant V as VM (Virtualization.framework)
    participant A as guest agent

    J->>R: New: lock runs/run-*/, clone the baseline into vm/
    J->>R: copy the plugin and file inputs into share/
    R->>G: start, gateway network only
    R->>V: configure and start, caffeinate the host
    Note over R,V: snapshot disk, read-only virtiofs share,<br/>vsock, network device if any
    loop every second, up to 15 min
        R->>A: GET /v1/info over vsock
    end
    R->>R: AgentVersion must match the host's
    J->>J: workflow requirements, SIP read live
    loop up to 5 min
        J->>A: GET /v1/info until a console user is logged in
    end
    J->>A: POST /v1/workdir, then the steps
    R->>V: stop
    R->>G: close, flush network.pcap
    J->>R: Close removes runs/run-*/
```

## Guest agent

`machbox-guest` is a LaunchDaemon in the guest, listening on vsock port `12345`. The host dials through `VZVirtioSocketDevice`; nothing else reaches it. Results only ever come back by the host asking for them:

```mermaid
flowchart LR
    subgraph Host["Host"]
        Client["agent.Client<br>internal/agent"]
        Out[("jobs/ID/<br>logs · outputs")]
    end
    subgraph Guest["Guest VM"]
        Agent["machbox-guest<br>LaunchDaemon, root"]
        Task["step processes<br>root, cwd: workdir"]
        TTY["attach session<br>console user, own pty"]
        Share["/tmp/machbox-share<br>read-only"]
        Work["/tmp/machbox-work<br>writable"]
    end

    Client -->|info, check, workdir, exec, exec/stream| Agent
    Client <-->|tty upgrade, frames both ways| Agent
    Agent --> Task
    Agent --> TTY
    Share -.->|read| Task
    Task -->|write| Work
    TTY -->|write| Work
    Work -.->|read through os.Root| Agent
    Agent -.->|GET /v1/files, host pulls| Client
    Client -->|capped at 512 MiB| Out
```

Requests are plain HTTP/1.1:

| Endpoint | Description |
|----------|-------------|
| `GET /v1/info` | OS, agent user, SIP state, `agent_version`, and the console user once their desktop is up |
| `GET /v1/check` | what is in place (`agent.CheckReport`); a macOS guest also writes it to a file for Machbox Setup |
| `POST /v1/workdir` | mount the share and create a writable work dir |
| `POST /v1/exec` | run a task to completion; JSON result |
| `POST /v1/exec/stream` | stream stdout as a chunked body; exit status in `X-Task-Error` / `X-Task-Timed-Out` trailers |
| `GET /v1/files?root=&path=` | read a regular file at `path` inside `root`, opened through `os.Root` (no `..` or symlink escape) |
| `POST /v1/tty` | with `Upgrade: machbox-tty`: run a command as a user on a new pseudo-terminal; after the `101`, the connection carries [frames](#plugins-and-jobs) both ways (`agent.WriteFrame`) |

Cancelling a request kills the task in the guest. A stream that hits its timeout ends normally with the output collected so far. Host and guest share `AgentVersion`; a mismatch requires `machbox vm setup`.

Machbox Setup installs it. The SwiftUI app on the guest disk compares its bundled `machbox-guest` with the installed one and, when they differ, asks for the user's password and runs its `install.sh` as root through `sudo`: it copies the agent and its launchd plist, restarts it, and turns on automatic login, which needs the password itself. The script runs once and exits, so no privileged interface stays in the baseline, where a sample running as the user could reach it. The password goes over stdin, one line for `sudo` and one for the script.

Everything else is the user's to set up; Machbox only checks it.

## Plugins and jobs

A plugin is a directory with a `plugin.yml` and the command-line tools its workflows run **inside the guest**. `machbox run [flags] <plugin> <workflow> [inputs...]` executes one workflow as a job; `<plugin>` is a plugin directory or an installed plugin (see below). Abridged from `testdata/plugins/demo`, a working example with sh-only tools:

```yaml
manifest_version: 1         # plugin contract version (plugin.ManifestVersion)
name: demo
version: 0.1.0
requires:                   # how baselines are matched: see Baselines
  macos: ">=13.0"           # comma-separated constraints: >= <= == > <
  # sip: disabled           # disabled | enabled | omitted (any)
  # features: [rosetta, clt] # baseline features, see below; omitted (any)
workflows:
  analyze:
    inputs:                 # declaration order = positional argument order (booleans excluded)
      sample:   { type: file, required: true }   # file: read-only in the guest
      duration: { default: "10" }                # string (default type)
      mode:     { values: [fast, slow], default: fast }  # values: the only ones accepted
      verbose:  { type: boolean }                # "true" or "false" (default); a bare --verbose sets it
    requires: { sip: disabled, features: [clt] } # adds to the plugin's; sip here wins
    env:                    # every step; a step's env overrides it; values are templates
      DEMO_DATA: "${{ plugin_dir }}/data"
    steps:
      - id: info
        run: [tools/info, -o, "${{ output }}", "${{ inputs.sample }}"]
        output: info.json               # copied back to the job directory
      - id: run
        run: [tools/run, -o, "${{ output }}", -d, "${{ inputs.duration }}", "${{ inputs.sample }}"]
        output: run.jsonl
        timeout: 5m                     # default 10m; a timeout fails the step
        continue_on_error: true         # a failure does not fail the job
      - id: report
        when: always                    # success (default) | failure | always
        run: [tools/report, -o, "${{ output }}", "${{ steps.info.output }}", "${{ steps.run.output }}"]
        output: report/report.json
  explore:
    inputs:
      sample: { type: file, required: true }
    steps:
      - id: info
        run: [tools/info, -o, "${{ output }}", "${{ inputs.sample }}"]
        output: info.json
      - id: session
        attach: [claude]                # instead of run: a session running claude (true: the login shell)
        when: always                    # also after a failure; no timeout applies
        output: notes.md                # collected when the session ends
```

Templates (in `run` and `attach`) only substitute: `${{ inputs.<name> }}`, `${{ output }}`, `${{ steps.<id>.output }}` and `${{ steps.<id>.status }}` (an earlier step; `succeeded`, `failed`, `timed_out` or `skipped`), `${{ plugin_dir }}`. A command with a slash (`tools/x`) is resolved in the plugin directory; a bare name in the guest `PATH` (the agent's includes Homebrew and `/usr/local/bin`; an `env` PATH replaces it). Only the command is resolved this way: a relative path in an argument is relative to the workdir, so pass plugin files as `${{ plugin_dir }}/<path>`, e.g. `run: [bash, "${{ plugin_dir }}/scripts/x.sh"]`. A required input cannot be empty, and no output may be the same as, or inside, another step's.

The agent starts at the login window, so a job waits for automatic login before the first step ([Runs](#runs)). Steps run as root, like the agent. Running the sample as the logged-in user (baselines log in automatically, see [Environment Setup](./environment-setup.md)) is up to the plugin: its root tools drop privileges when they launch the sample. Host safety never relies on that.

Once a sample runs, it controls the guest, agent included, so the host trusts nothing the guest sends to be small or timely: it enforces every timeout itself (plus a 30 s grace), caps step logs at 64 MiB and outputs at 512 MiB, and strips control characters from guest error text before storing or printing it.

In the guest, the plugin directory and file inputs are on the read-only share (`plugin/`, `inputs/<input>/<file name>`). `${{ inputs.sample }}` is the absolute path of that file on the share; a tool that needs to change it (clear its attributes, make it executable, unpack it in place) copies it into the workdir first. Every step runs with the same writable workdir as cwd. The guest never writes to the host: after each step the host pulls its declared output through `GET /v1/files`.

An attach step logs the terminal in to the guest instead of running a task: the console user, in the workdir (given to them first), running its command in a login shell, or the login shell itself. The step ends with the session: the command exits or `~.` disconnects; no timeout applies. It fails only if the session cannot open or breaks, not on the command's exit status, and `when`, `continue_on_error`, `env` and `output` work as for any step; the next steps run after it. Closing the window, the guest shutting down, or SIGHUP or SIGTERM to machbox end the session and the run with it, which fails no step: the job keeps the result so far. Without a terminal on stdin and stdout, machbox skips attach steps, with a warning, and refuses a workflow of nothing else.

The guest agent opens the session's terminal (`POST /v1/tty`): a pseudo-terminal that belongs to the console user (group `tty`, mode 0620, as login leaves it), whose command runs as that user, with their groups and a login's environment (`HOME`, `USER`, `SHELL`, `PATH`, and their own `TMPDIR`) plus the host terminal's `TERM`, `COLORTERM`, `LANG` and `LC_*`, in a new session with the terminal as its controlling one. The guest needs no network. The console user name the guest reports is checked on both sides.

The connection carries frames, a type byte and a big-endian length before each payload, capped at 64 KiB both ways: keyboard input and window sizes go to the guest, terminal output and finally the exit status (128+n for a signal) come back. machbox puts the host terminal in raw mode for the session, follows its size on `SIGWINCH`, reads `~.` at the start of a line as disconnect (`~~` sends a `~`), and stops reading the keyboard before it gives the terminal back. Neither side waits on the other to read input, so a stuck guest cannot block `~.`, and a program that reads no input cannot keep the agent from seeing the host go; a full queue drops input. When the host goes away, the agent closes the terminal and hangs up the session's processes, then kills them 3 s later if its leader is still there. machbox logs to the job's `machbox.log` while the session owns the terminal. `testdata/plugins/demo`'s `attach-check` workflow checks a session in a real guest; `explore` is a login shell to try `~.` and resizing in.

On the host, a job keeps only `~/.machbox/jobs/<id>/`:

| Path | Purpose |
|------|---------|
| `job.json` | plugin, inputs, baseline, guest info, status/error/timing of every step |
| `logs/<step>.log` | step stdout and stderr |
| `outputs/<output>` | each step's output, including partial output of a failed step |
| `network.pcap` | with `--pcap`: the guest's traffic ([Network](#network)) |
| `machbox.log` | with an attach step: machbox's log during its sessions |

Installed plugins ([usage](./plugins.md)) live in `~/.machbox/plugins/<owner>/<repo>/`: the repository, not the manifest `name`, identifies a plugin, so two plugins sharing a name never replace each other. `plugin install` downloads the release asset ([layout](./plugins.md#writing-a-plugin)). It checks GitHub's SHA-256 digest of the asset when GitHub reports one, accepts only regular files and directories, and records the tag in `.machbox-source.json`; `plugin update` reinstalls when the latest tag differs, swapping the directory in one rename.

`internal/job` tests run the demo plugin's workflows against a loopback agent.

## Network

The network carries the guest's traffic; with `gateway`, the egress policy decides what it reaches. Each comes from `machbox run --network` / `--egress`, else the workflow's `network` / `egress` (logged when they apply), else `none`. A workflow's `egress` goes with its `network`: `--network` alone means egress `none`.

| Network | |
|---------|-|
| `none` | no network device |
| `nat` | vz NAT (vmnet): the guest reaches whatever the host can, its LAN included; the system forwards the traffic, so no policy applies and it cannot be captured |
| `gateway` | user-mode gateway on the host, under its egress policy; `--pcap` captures it |

| Egress (`gateway` only) | The guest reaches |
|--------|-------------------|
| `none` | nothing beyond the gateway itself (below) |
| `public` | public addresses |
| `all` | whatever the host can, its LAN included, but not the host itself |

```mermaid
flowchart LR
    NIC["guest virtio-net"]
    subgraph GW["gateway, on the host"]
        Relay["relay<br>checks every guest frame"]
        subgraph Stack["gvisor-tap-vsock stack"]
            Svc["192.168.127.1<br>DHCP · DNS · proxies port 80"]
            Fwd["forwarders<br>dial from the host"]
        end
    end
    Pcap[("network.pcap")]
    Drop["dropped silently"]
    Net(("what the egress<br>policy allows"))
    Res["host resolver"]
    Up(("AI upstream"))

    NIC <-->|socketpair| Relay
    Relay -->|allowed| Stack
    Relay -->|refused| Drop
    Relay -->|every frame, with pcap| Pcap
    Fwd --> Net
    Svc -->|other names, egress public or all| Res
    Svc -->|key added on the host| Up
```

The gateway (`internal/gateway`) attaches the guest to a gvisor-tap-vsock stack over a datagram socketpair (`VZFileHandleNetworkDeviceAttachment`); `Run.Boot` owns its lifetime. The stack's forwarders dial whatever address a packet is for, so a relay between the VM and the stack checks every guest frame first. Every policy drops frames for loopback, multicast, broadcast, `0.0.0.0/8` (which reaches the host's loopback on macOS) and the host's own interface addresses, re-read every 5 s: the gateway dials from the host, so a connection to one of them would go over loopback, past the host's firewall. `public` also drops those for:

- private addresses (10/8, 172.16/12, 192.168/16, fc00::/7), the guest subnet (192.168.127.0/24) included;
- link-local (169.254/16, fe80::/10, cloud metadata included);
- shared address space (100.64/10): carrier-grade NAT, and the peers of Tailscale and similar overlay VPNs.

With `all`, the LAN is reachable only if the app machbox runs in (Terminal, an IDE…) has macOS's Local Network permission; otherwise the guest's connections to it are refused.

On the gateway itself (192.168.127.1), under every policy, the guest reaches only DHCP, DNS and the [proxies](#proxies), if any. DNS answers the proxies' names itself; with `none` it answers no other name, so no query reaches the host's resolver (a way out, by DNS tunnelling); otherwise the host's resolver answers, so with `public` internal names resolve but their addresses stay unreachable. IPv6 is not routed. Refused frames are dropped silently, so a refused connection times out in the guest rather than failing fast; each refused unicast destination is logged once (up to 64); multicast and broadcast, routine OS chatter, are dropped without a log.

With `--pcap`, every frame, refused ones included, goes to `network.pcap` in the job directory, written by the host, never pulled from the guest. Frames reach the file within a second, so a crash loses little. The file is capped at 1 GiB: later frames still pass but are not captured, and machbox logs how many.

`testdata/plugins/demo`'s `network` and `ai` workflows check a real guest: their `probe` step records what each URL returned (`probe.jsonl`).

### Proxies

A workflow's `proxies` let the guest use API keys that stay on the host, for AI agents (Claude Code, Codex, Gemini CLI…) or any other HTTP API:

```yaml
workflows:
  explore:
    network: gateway        # egress none: the guest reaches only the proxies
    proxies:
      - host: machbox.internal                # the name the guest uses
        upstream: https://api.anthropic.com   # base URL; the request's path is appended
        auth: { type: anthropic, env: ANTHROPIC_API_KEY }
      - host: vt.machbox.internal
        upstream: https://www.virustotal.com/api/v3
        auth: { header: x-apikey, env: VT_API_KEY }
    steps:
      - id: claude
        attach: [claude]
```

The gateway's DNS answers each `host` with its own address, where port 80 serves plain HTTP (`internal/gateway.Proxy`) and routes by the `Host` header; other names get 404. A request goes to its proxy's `upstream` plus its path and query, from the host (`HTTPS_PROXY` applies), with `auth` applied; responses stream (SSE).

`auth` puts the key, read from the host variable `env` when the run starts, in place of whatever the guest sent there:

| `auth` | the request gets |
|---|---|
| `type: openai` | `Authorization: Bearer <key>` |
| `type: anthropic` | `x-api-key: <key>` |
| `type: gemini` | `x-goog-api-key: <key>` |
| `header: <name>`, `prefix` optional | `<name>: <prefix><key>` |
| `query: <name>` | `<name>=<key>` in the query |

The presets first drop any `Authorization`, `x-api-key`, `x-goog-api-key` or `key` query parameter the guest sent, so a client may use any of its provider's schemes. Without `auth`, the guest's credentials pass unchanged.

- `proxies` need `network: gateway` (and `--network gateway`, if given), with any egress. `host` is `machbox.internal` or `<name>.machbox.internal`, in lower case, one proxy each.
- With `auth`, `upstream` must be `https` unless on the host's loopback.
- The key is never in the guest, nor in `network.pcap`: where a response header echoes it (a redirect's `Location` with a `query` key, say), in any encoding, the guest gets `machbox` instead. Bodies pass as they are. Logs show the path, never the query.
- A proxy dials only its `upstream`, and only public addresses, whatever the egress: what egress `public` refuses, it refuses on every address it dials, so names resolving there too. `machbox run --allow-local-proxy` lifts this, e.g. for a model server at `http://127.0.0.1:11434`. Through the host's `HTTPS_PROXY`, the host resolves and checks the name first, refusing one it cannot resolve; the proxy resolves it again, so DNS rebinding can get past.
- The guest chooses the method, path and body, so it can make any request the key allows. Redirects are passed back, not followed.
- Only API keys work: subscription logins (Claude Pro/Max, ChatGPT, Google sign-in) are OAuth flows tied to the provider's own endpoints.
- A plugin's `proxies` decide which host variables go where: check them in a plugin you did not write, and before passing `--allow-local-proxy`.

machbox does not configure the guest's clients: point them at the `host` in the baseline ([Environment Setup](./environment-setup.md#ai-agents)) or with a step's `env`.


## Packages

The host and the guest system are separate. VMs are in `internal/platform/vz`, behind `platform.Machine`, which also keeps the Mac awake while one runs. What else only works on a Mac host sits next to its one user, in `_darwin.go` files: cloning files into the share (`internal/run`), quarantining outputs (`internal/job`). What is specific to macOS as a guest is in `internal/guest/macos`, behind `platform.GuestOS`, and in `guest-agent/macos`, which runs in the guest. `Baseline.Guest` picks the guest system by the record's `guest_os` (macOS when it has none). Jobs reach the guest system only through `Baseline.Check` before the boot and `run.Session` after it. `internal/run` uses `internal/baseline`, never the other way round. What only runs in the guest is in `guest-agent`; `internal/agent` holds the protocol and the host's client. `guest-agent/server` is the same for every guest system: what differs is passed to its `Server` by `guest-agent/<system>`. Only what depends on the kernel differs there (`system_darwin.go`, `system_linux.go`): how it watches a process exit, how many groups a process can have.

| Package | Role |
|---------|------|
| `cmd` | CLI: `vm import/list/rename/duplicate/setup/remove`, `plugin install/list/update/remove`, `run`, `job prune` |
| `internal/baseline` | baselines: records (`baseline.json`), lifecycle (import, setup, duplicate, remove), locks, snapshots |
| `internal/run` | disposable runs: snapshot and share directories, boot, the session with the guest |
| `internal/platform` | what machbox needs of a VM (`Machine`) and of a guest system (`GuestOS`), network and boot options |
| `internal/platform/vz` | VMs on `Virtualization.framework`, their window, keeping the host awake |
| `internal/guest/macos` | macOS as a guest: baseline bundle format, VirtualBuddy import, setup, boot configuration, the wait for the login |
| `internal/guest/macos/flow` | flow control both ends of a macOS guest's vsock need |
| `internal/gateway` | `--network gateway`: gvisor-tap-vsock stack, egress policy, DNS, pcap capture, proxies |
| `internal/agent` | guest agent HTTP API: the protocol and the host's client |
| `internal/plugin` | `plugin.yml` loading, validation, templates, requirements, workflow arguments |
| `internal/plugin/store` | installed plugins: GitHub release download, verification, extraction |
| `internal/job` | job directory and record, step execution in the guest, output collection |
| `internal/assets` | `~/.machbox` layout, embedded guest DMG |
| `internal/logger` | logrus setup for `--log-level`, `--log-json` |
| `guest-agent` | `machbox-guest` daemon |
| `guest-agent/server` | the API's guest side: tasks, files, terminal sessions |
| `guest-agent/vsock` | AF_VSOCK listener of the agent, accepts the host only |
| `guest-agent/macos` | its guest info, `check` and share mount for macOS guests; `app/` Machbox Setup and its `install.sh` |
