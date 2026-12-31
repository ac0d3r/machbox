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
        HTTP["<b>HTTP services</b><br>the plugin's scripts"]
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
    Stack -->|"evil.test"| HTTP

    classDef host fill:#dbeafe,stroke:#2563eb,color:#0f172a
    classDef guest fill:#fecaca,stroke:#dc2626,color:#0f172a
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#0f172a
    class Base,Inputs,Plugin,Out,Stack,Egress,Proxy,HTTP host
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
        Lin["<b>cloud-init</b><br>installs the agent by itself"]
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

`vm import` does all of this; `vm setup` repeats the setup of a baseline, to update the agent or install tools.

| | macOS | Linux |
|---|---|---|
| Files in `~/.machbox/vms/<uuid>/` | `Disk.img`, `AuxiliaryStorage`, `HardwareModel`, `MachineIdentifier`, `config.json` | `Disk.img`, `EFIVariables`, `MachineIdentifier` |
| Hardware | as in VirtualBuddy | 4 CPUs, 4 GiB of memory, 64 GiB sparse disk |
| Agent installed from | `guest.dmg` | `linux-seed.iso`; `vm setup` has the old agent install the new one |
| Tools installed in | the VM window | a terminal, in a boot of its own with `nat`; `vm setup --agent-only` skips it |
| Check | every few seconds until the window closes; the last one that passed counts | after a clean shutdown and another boot, without the seed disk or a network |
| Terminal user | the one logged in automatically | the first ordinary user who can log in, e.g. `ubuntu` |

- **Valid** only once checked: a directory without `baseline.json` is an unfinished import.
- **Features** in `baseline.json`, e.g. `rosetta` or `sip-disabled`, are matched with a plugin's `requires`.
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

The host asks, the agent does; the guest never contacts the host by itself.

```mermaid
%%{init: {"flowchart": {"wrappingWidth": 320, "rankSpacing": 60}}}%%
flowchart LR
    subgraph Host["Host: machbox"]
        Run["<b>Run a step</b>"]
        Pull["<b>Pull an output</b>"]
        Term["<b>Open a terminal</b>"]
        Client["<b>Client</b><br>internal/agent"]
    end
    subgraph Guest["Guest"]
        Server["<b>Server</b><br>machbox-guest, root<br>vsock port 12345"]
        Proc["<b>Step process</b><br>root, in the workdir"]
        File["<b>Output file</b><br>in the workdir"]
        Shell["<b>Login shell</b><br>session user, own pty"]
    end

    Run --> Client
    Pull --> Client
    Term --> Client
    Client <-->|"HTTP/1.1<br>over vsock"| Server
    Server -->|"/v1/exec/stream"| Proc
    Server -->|"/v1/files"| File
    Server -->|"/v1/tty"| Shell

    classDef host fill:#dbeafe,stroke:#2563eb,color:#0f172a
    classDef guest fill:#fecaca,stroke:#dc2626,color:#0f172a
    class Run,Pull,Term,Client host
    class Server,Proc,File,Shell guest
    style Host fill:#eff6ff,stroke:#2563eb,color:#0f172a
    style Guest fill:#fef2f2,stroke:#dc2626,color:#0f172a
```

- **Directories**: `/tmp/machbox-share` is read-only, with the plugin's tools and inputs; steps run and write in the workdir, `/tmp/machbox-work`.
- **Trust**: a sample may control the agent, so the host sets the limits: its own timeouts, 64 MiB for a log, 512 MiB for an output.
- **Access**: the agent accepts only the host, not processes in the guest. It needs no network.
- **Cancelling** a request kills its task.
- **Version**: `AgentVersion` must match the host's; `machbox vm setup` updates the agent.

The rest of the API: `/v1/info` (what the guest is), `/v1/check` (what it has, for setup), `/v1/workdir` (set up both directories) and `/v1/exec` (short tasks).

## Jobs

A job runs the steps of a plugin's workflow ([writing one](./plugins.md#writing-a-plugin)) in order. After a failure, each step's `when` decides whether it still runs:

```mermaid
flowchart LR
    A["<b>unpack</b><br><br>✓ succeeded"]
    B["<b>analyze</b><br><br>✗ failed"]
    C["<b>upload</b><br>when: success (default)<br>– skipped"]
    D["<b>debug</b><br>when: failure<br>✓ runs"]
    E["<b>report</b><br>when: always<br>✓ runs"]
    F(["<b>Job: failed</b>"])

    A --> B --> C --> D --> E --> F

    classDef ok fill:#dcfce7,stroke:#16a34a,color:#0f172a
    classDef bad fill:#ffedd5,stroke:#ea580c,color:#0f172a
    classDef skip fill:#f3f4f6,stroke:#9ca3af,color:#6b7280,stroke-dasharray:5 5
    class A,D,E ok
    class B,F bad
    class C skip
```

- Without a failure, only `debug` would be skipped. With `continue_on_error`, `analyze` would not count as failed.
- The output of a failed step is kept too, if it wrote one.

## Network

A workflow, or `machbox run --network`, picks one:

- `none` (default): no network card.
- `gateway`: through machbox, under an egress policy.
- `nat`: through macOS, with no policy; the guest can reach the LAN and the Mac itself.

With `gateway`, the egress policy decides what the guest reaches:

| | `none` (default) | `public` | `all` |
|---|---|---|---|
| the workflow's [proxies](#proxies), e.g. `machbox.internal` | ✓ | ✓ | ✓ |
| the workflow's [HTTP services](#http-services), e.g. `evil.test` | ✓ | ✓ | ✓ |
| public addresses, e.g. `example.com` | ✗ | ✓ | ✓ |
| private addresses, e.g. `192.168.1.1` | ✗ | ✗ | ✓ |
| **the Mac itself**, loopback included | ✗ | ✗ | ✗ |

- **Every frame** is checked before the network stack (gvisor-tap-vsock), which would connect to anything. Refused ones are dropped, so connections time out.
- **DNS**: with `none`, only the workflow's own names (proxies, HTTP services, `dns`) resolve, as queries could carry data out.
- **[`dns`](./plugins.md#dns)** changes what a name resolves to, not what the guest reaches: every frame's address is checked, whatever name it came from.
- **Private** includes link-local, cloud metadata and `100.64.0.0/10` (Tailscale). For the LAN, macOS must also allow Local Network access to the app machbox runs in.
- **`--pcap`** captures all frames on the host, refused ones too, up to 1 GiB.

### Proxies

A proxy lets the guest use an API without having its key ([configuration](./plugins.md#proxies)):

```mermaid
%%{init: {"flowchart": {"wrappingWidth": 320, "rankSpacing": 60}}}%%
flowchart LR
    Guest["<b>Guest</b><br>http://machbox.internal/v1/messages<br>key: placeholder"]
    Proxy["<b>Proxy, on the host</b><br>puts in the key from<br>$API_KEY"]
    API["<b>Upstream</b><br>https://api.example.com/v1/messages<br>key: the real one"]

    Guest --> Proxy --> API

    classDef host fill:#dbeafe,stroke:#2563eb,color:#0f172a
    classDef guest fill:#fecaca,stroke:#dc2626,color:#0f172a
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#0f172a
    class Guest guest
    class Proxy host
    class API ext
```

- **The key** stays out of the log and of what the guest gets, unless the API repeats it in a response body. The guest can still make any request the key allows.
- **Upstreams** must have public addresses, unless `--allow-local-proxy` is given. Behind an `HTTPS_PROXY`, DNS rebinding can get around this.

### HTTP services

An HTTP service answers the guest with a script of the plugin ([configuration](./plugins.md#http-services)), the only code of a plugin that runs on the host:

- **Where**: on `192.168.127.1`, the gateway's address in the VM's network, not on a port of the Mac.
- **The interpreter** ([moejs](https://github.com/MoeForge/moejs), JavaScript in Go) has no network, processes or environment. It reads only the plugin's own text files, and only before it sees the request.
- **Limits**: of at most 64 requests at a time, 4 run and the others wait; more get a 503. Each has a new interpreter, with [limits](./plugins.md#http-services) on time, memory and size.
- **The risk**: the interpreter runs inside machbox, which holds the proxies' keys. A bug in it could let the guest crash the run or, at worst, take over machbox.
