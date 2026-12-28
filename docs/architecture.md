# Architecture

machbox runs plugin workflows in disposable macOS and Linux guests on Apple's `Virtualization.framework`.

```mermaid
flowchart LR
    Base[("<b>Baseline</b><br>a VM set up once")]
    Inputs["<b>Inputs</b><br>sample, options"]
    Plugin["<b>Plugin</b><br>workflow, tools"]

    subgraph VM["Disposable VM"]
        Agent["<b>Agent</b>"]
        Step["<b>Steps</b><br>tools, sample"]
        NIC["<b>Network card</b><br>optional"]
        Agent --> Step
        Agent ~~~ NIC
    end

    Out[("<b>Results</b><br>logs, outputs")]
    subgraph GW["Gateway"]
        Stack["<b>gvisor-tap-vsock</b><br>every frame checked"]
        Egress["<b>Egress policy</b><br>none, public, all"]
        Proxy["<b>Proxies</b><br>add the API key"]
    end
    Net(("Internet"))
    API(["api.example.com"])

    Base -->|"disk: snapshot"| VM
    Inputs -->|arguments| Plugin
    Plugin -->|"vsock: step by step"| Agent
    Plugin -->|"virtiofs: tools + sample, read-only"| VM
    Step -->|"vsock: pulled by the host"| Out
    NIC -->|"all traffic"| Stack
    Stack -->|"other addresses"| Egress --> Net
    Stack -->|"machbox.internal"| Proxy -->|upstream| API

    classDef host fill:#dbeafe,stroke:#2563eb,color:#0f172a
    classDef guest fill:#fecaca,stroke:#dc2626,color:#0f172a
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#0f172a
    class Base,Inputs,Plugin,Out,Stack,Egress,Proxy host
    class Agent,Step,NIC guest
    class Net,API ext
    style GW fill:#eff6ff,stroke:#2563eb,color:#0f172a
    style VM fill:#fef2f2,stroke:#dc2626,stroke-width:2px,color:#0f172a
```

One pass through this is a job. Blue is the trusted host, red the guest, hostile once a sample runs, grey the outside, here and below.

- The guest cannot write to the host: the host pulls the results, with its own caps and timeouts.
- There is no network by default; `nat` goes around the gateway, so no policy applies.

## Baselines

```mermaid
flowchart LR
    VB["<b>.vbvm</b><br>VirtualBuddy, macOS"]
    Img["<b>Cloud image</b><br>raw or qcow2, Linux"]

    subgraph Setup["Setup: boots the baseline itself"]
        Mac["<b>Machbox Setup</b><br>the user runs it in the VM window"]
        Lin["<b>cloud-init</b><br>no window, no network"]
        Check["<b>Check</b><br>by the agent"]
    end

    Base[("<b>Baseline</b><br>disk + baseline.json")]
    Run["<b>Disposable VM</b><br>one per machbox run"]

    VB -->|APFS clone| Mac -->|agent, automatic login| Check
    Img -->|convert to raw| Lin -->|agent| Check
    Check -->|passed| Base
    Base -->|"snapshot (APFS clone)"| Run

    classDef host fill:#dbeafe,stroke:#2563eb,color:#0f172a
    classDef guest fill:#fecaca,stroke:#dc2626,color:#0f172a
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#0f172a
    class Base host
    class Mac,Lin,Check,Run guest
    class VB,Img ext
    style Setup fill:#fef2f2,stroke:#dc2626,color:#0f172a
```

`vm import` does all of this; `vm setup` repeats the setup of a baseline, e.g. to update the agent.

| | macOS | Linux |
|---|---|---|
| Files in `~/.machbox/vms/<uuid>/` | `Disk.img`, `AuxiliaryStorage`, `HardwareModel`, `MachineIdentifier`, `config.json` | `Disk.img`, `EFIVariables`, `MachineIdentifier` |
| Hardware | as in VirtualBuddy | 4 CPUs, 4 GiB of memory, 64 GiB sparse disk |
| Agent installed from | `guest.dmg` | `linux-seed.iso`; `vm setup` has the old agent install the new one |
| Check | every few seconds until the window closes; the last one that passed counts | after a clean shutdown and a second boot, without the seed disk |
| Terminal user | the one logged in automatically | the first ordinary user who can log in, e.g. `ubuntu` |

- **Valid** only once checked: a directory without `baseline.json` is an unfinished import.
- **Features** in `baseline.json`, e.g. `rosetta` or `sip-disabled`, are matched with a plugin's `requires`. A plugin is for macOS unless it requires `os: linux`.
- **Clones** are instant and take no space until changed, but need the source on the same APFS volume as `~/.machbox`. Only a qcow2 image can be elsewhere.
- **Locks**: a baseline being set up or removed cannot be used; commands fail at once instead of waiting.
- **qcow2** images with a backing file are refused: it could be any file on the host.

## Runs

```mermaid
%%{init: {"flowchart": {"wrappingWidth": 320, "rankSpacing": 70}}}%%
flowchart LR
    subgraph Work["A failure or Ctrl-C skips to the cleanup"]
        direction LR
        Prepare["<b>1. Prepare</b><br>• pick a baseline<br>• take a snapshot of it<br>• share the plugin: tools, inputs"]
        Boot["<b>2. Boot</b><br>• start the gateway and the VM<br>• wait for the agent<br>• check version, requirements"]
        Session["<b>3. Session</b><br>• macOS: wait for automatic login<br>• Linux: nobody logs in, go on<br>• both: set up share and workdir"]
        Steps["<b>4. Steps</b><br>• run them one by one<br>• stream logs, pull outputs<br>• record each result"]
        Prepare --> Boot --> Session --> Steps
    end
    Clean["<b>5. Clean up</b><br>• stop the VM, close the gateway<br>• discard the snapshot<br>• record the job's result"]
    Steps --> Clean

    classDef stage fill:#dbeafe,stroke:#2563eb,color:#0f172a,text-align:left
    classDef differs fill:#fef9c3,stroke:#ca8a04,color:#0f172a,text-align:left
    class Prepare,Boot,Steps,Clean stage
    class Session differs
    style Work fill:none,stroke:#93c5fd,stroke-dasharray:5 5
```

- **Directory**: `~/.machbox/runs/run-*/` has `vm/` (the snapshot), `share/` and `.lock`. The next run deletes any a crash left behind.
- **Requirements** are checked before the snapshot, against the baseline's record, and again on the live guest.
- **Timeouts**: 15 minutes for the agent, 5 for the login.
- **Files** go in without extended attributes; outputs come back quarantined and not executable.
- **Sleep**: the Mac stays awake while a VM runs, unless its lid is closed.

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

In a macOS guest, Machbox Setup installs it ([Linux](#baselines) uses cloud-init). The SwiftUI app on the guest disk compares its bundled `machbox-guest` with the installed one and, when they differ, asks for the user's password and runs its `install.sh` as root through `sudo`: it copies the agent and its launchd plist, restarts it, and turns on automatic login, which needs the password itself. The script runs once and exits, so no privileged interface stays in the baseline, where a sample running as the user could reach it. The password goes over stdin, one line for `sudo` and one for the script.

Everything else is the user's to set up; Machbox only checks it.

## Plugins and jobs

A plugin is a directory with a `plugin.yml` and the command-line tools its workflows run **inside the guest**. `machbox run [flags] <plugin> <workflow> [inputs...]` executes one workflow as a job; `<plugin>` is a plugin directory or an installed plugin (see below). Abridged from `testdata/plugins/demo`, a working example with sh-only tools:

```yaml
manifest_version: 1         # plugin contract version (plugin.ManifestVersion)
name: demo
version: 0.1.0
requires:                   # how baselines are matched: see Baselines
  # os: linux               # macos (default) | linux, which excludes macos and sip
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
