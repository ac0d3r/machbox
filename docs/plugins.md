# Plugins

A plugin bundles tools and workflows in `plugin.yml`; `machbox run` executes one workflow in a disposable VM.

## Download

A plugin is a directory; there is nothing to install. Download a release, or clone the repository if its tools need no build:

```sh
curl -fL https://github.com/user/machbox-plugin/releases/latest/download/machbox-plugin.tar.gz | tar xz
```

To update a plugin, replace its directory with a newer release; to remove it, delete the directory.

**Only run plugins you trust**: machbox does not check where one came from. Read its `plugin.yml` first, above all each workflow's [`network`](#network), which decides what the guest reaches, which host variables go where and which [scripts](#http-services) run on the host.

## Run

```sh
machbox run ./machbox-plugin                  # list its workflows
machbox run ./machbox-plugin analyze --help   # a workflow's inputs
machbox run ./machbox-plugin analyze ./sample.zip
```

Flags go before the plugin:

| Flag | |
|------|-|
| `-m`, `--vm <uuid-or-name>` | the baseline; default: the only one that meets the requirements |
| `--network <mode>` | `none`, `nat` or `gateway` ([network](./architecture.md#network)); default: the workflow's |
| `--egress <policy>` | with `gateway`: `none`, `public` or `all`; default: the workflow's, or `none` with `--network` |
| `--pcap` | with `gateway`: capture the guest's traffic |
| `--allow-local-proxy` | let [proxies](#proxies) reach the host and private networks, e.g. a model server on the host |
| `--gui` | show the VM window |
| `--show-output` | also print step output |

To change a plugin, e.g. a workflow's `network`, edit its `plugin.yml`.

### Results

The job directory, `~/.machbox/jobs/<id>/`, is printed when the job ends:

| Path | |
|------|-|
| `job.json` | plugin, inputs, baseline, guest; status, error and times of every step |
| `logs/<step>.log` | the step's stdout and stderr |
| `outputs/<output>` | the step's output, also a failed step's |
| `network.pcap` | the guest's traffic, with `--pcap` |
| `machbox.log` | machbox's own log during terminal sessions |

`machbox job prune` removes finished jobs, after asking (`-y` to skip).

## Writing a plugin

A plugin is a directory with a `plugin.yml` and the tools its workflows run in the guest. Working examples: `testdata/plugins/demo` and, for Linux, `demo-linux`.

```yaml
manifest_version: 2
name: demo
version: 0.1.0
requires:                   # which baselines fit
  os: macos                 # macos | linux; required
  version: ">=13.0"         # macOS version: >= <= == > <, comma-separated
  # kernel: ">=6.8"         # with os: linux, instead of version
  # sip: disabled           # macOS only: disabled | enabled
  # features: [rosetta]     # as machbox vm list shows them
workflows:
  analyze:
    inputs:                 # positional in this order, except booleans
      sample:   { type: file, required: true }
      duration: { default: "10" }                # a string
      mode:     { values: [fast, slow], default: fast }  # one of these
      verbose:  { type: boolean }                # --verbose sets it
    requires: { sip: disabled, features: [clt] } # adds to the plugin's
    env:                    # for every step; a step can have its own
      DEMO_DATA: "${{ plugin_dir }}/data"
    steps:
      - id: info
        run: [tools/info, -o, "${{ output }}", "${{ inputs.sample }}"]
        output: info.json               # pulled to the job directory
      - id: run
        run: [tools/run, -o, "${{ output }}", -d, "${{ inputs.duration }}", "${{ inputs.sample }}"]
        output: run.jsonl
        timeout: 5m                     # default 10m
        continue_on_error: true         # its failure does not fail the job
      - id: report
        when: always                    # success (default) | failure | always
        run: [tools/report, -o, "${{ output }}", "${{ steps.info.output }}", "${{ steps.run.output }}"]
        output: report/report.json
```

### Templates

`run`, `attach` and `env` can use:

| Template | |
|---|---|
| `${{ inputs.<name> }}` | an input; for a file, its path in the guest |
| `${{ output }}` | this step's `output` |
| `${{ steps.<id>.output }}` | an earlier step's output, missing if it wrote none |
| `${{ steps.<id>.status }}` | `succeeded`, `failed`, `timed_out` or `skipped` |
| `${{ plugin_dir }}` | the plugin's directory in the guest |

### Steps

- **Commands** with a slash (`tools/x`) are in the plugin directory, others in the guest's `PATH`. Paths in arguments are relative to the workdir: pass plugin files as `${{ plugin_dir }}/<path>`.
- **Files**: steps share one writable workdir; the plugin and inputs are read-only. Copy a sample to change it, make it executable or unpack it.
- **User**: steps run as root. A tool that runs a sample as the logged-in user drops its privileges itself.
- **Outputs** cannot be the same as, or inside, another step's.
- **Failures**: see [which steps still run](./architecture.md#jobs).

### Attach steps

`attach: [command]`, instead of `run`, opens a terminal in the guest as the logged-in user; `attach: true` opens their login shell.

- It ends when the command exits, whatever its status, or with `~.` at the start of a line (`~~` sends a `~`). There is no timeout.
- Closing the VM window or the terminal ends the job too, keeping the results so far.
- Without a terminal, attach steps are skipped; a workflow of nothing else is refused.

### Network

`network` is the guest's [network](./architecture.md#network) when `machbox run` has no `--network`: a mode, `none` (default), `nat` or `gateway`, or a mapping to set more. The rest needs `mode: gateway`:

```yaml
workflows:
  fetch:
    network:
      mode: gateway
      egress: public        # none (default) | public | all
      # proxies: [...]      # APIs whose key stays on the host
      # dns: [...]          # what names resolve to
      # http: [...]         # servers written in JavaScript
```

In `manifest_version: 1`, which machbox no longer accepts, `egress` and `proxies` were next to `network`, not under it.

### Proxies

`proxies` let the guest use an API whose key stays on the host ([how it works](./architecture.md#proxies)):

```yaml
workflows:
  explore:
    network:
      mode: gateway
      proxies:
        - host: machbox.internal                # the name the guest uses
          upstream: https://api.anthropic.com   # the request's path is appended
          auth: { type: anthropic, env: ANTHROPIC_API_KEY }
        - host: vt.machbox.internal
          upstream: https://www.virustotal.com/api/v3
          auth: { header: x-apikey, env: VT_API_KEY }
    steps:
      - id: claude
        attach: [claude]
```

`auth` replaces the guest's key with the one in the host variable `env`; without it, the guest's is passed on:

| `auth` | the request gets |
|---|---|
| `type: openai` | `Authorization: Bearer <key>` |
| `type: anthropic` | `x-api-key: <key>` |
| `type: gemini` | `x-goog-api-key: <key>` |
| `header: <name>`, `prefix` optional | `<name>: <prefix><key>` |
| `query: <name>` | `<name>=<key>` in the query |

- They need `mode: gateway`, with any `egress`.
- `host` is `machbox.internal` or `<name>.machbox.internal`. The guest uses `http`, and its clients must be pointed there, in the baseline ([AI Agents](./environment-setup.md#ai-agents)) or with a step's `env`.
- `upstream` must be `https` with `auth`, unless it is on the host. Redirects are not followed.
- Only API keys work, not subscription logins such as Claude Pro or ChatGPT.
- **Check the `proxies` of a plugin you did not write**: they decide which host variables go where.

### DNS

`dns` sets what names resolve to in the guest, real domains included:

```yaml
workflows:
  attack:
    network:
      mode: gateway
      dns:
        - host: c2.evil.com                    # or "*.evil.com"
          answers: [gateway]                   # IPv4 addresses; gateway is where the HTTP services are
        - host: a.rebind.test
          answers: [gateway, 127.0.0.1]        # the attacker's server, then the target: here, the guest itself
          rebind: sequence                     # the default
          ttl: 0                               # seconds; the default
      http:                                    # the attacker's server
        - { host: a.rebind.test, port: 8080, script: services/attack.js }
```

With several `answers`, the address changes from one query to the next, to test what a DNS rebinding attack reaches. `rebind` says how:

| `rebind` | with `answers: [A, B]`, queries get |
|---|---|
| `sequence` | A, B, B, B... |
| `round-robin` | A, B, A, B... |
| `random` | A or B |
| `all` | A and B, each time |

- **Addresses**: the `egress` must let the guest reach the `answers`; its own, such as `127.0.0.1`, and `gateway` always work.
- **Names**: `"*.evil.com"` (in quotes) is every name below `evil.com`, not `evil.com` itself. Names not listed resolve as the `egress` allows. `.internal` is for the [proxies](#proxies).
- **Only the gateway's DNS over UDP**, which the guest uses by default, gives these answers: not DNS over TCP (`dig +tcp`) or HTTPS, nor another server.

For rebinding:

- **Queries**: only those for IPv4 addresses count, and one a resolver sends again counts once. A client may still make more than expected: repeat an address, `[A, A, B]`, to give it more than one. With a wildcard, each name counts its own queries, so a new name starts over.
- **Caches** can keep an address for longer than its `ttl`: macOS 15 keeps one for about 15 seconds, even with `ttl: 0`. Keep trying, or clear the cache in a step with `killall -HUP mDNSResponder`; browsers have their own. A client may also keep using an open connection: have the server close it.
- For a browser both servers must use the same port, or they are not the same origin.
- A working example, with the attacker's server on the gateway and the victim's in the guest: `rebind` in `testdata/plugins/demo-linux`.

### HTTP services

`http` gives the guest servers written in JavaScript, such as an attacker's page or a fake API. They run on the host ([how it works](./architecture.md#http-services)):

```yaml
workflows:
  attack:
    network:
      mode: gateway
      http:
        - host: evil.test              # or "*.evil.test"
          port: 8080                   # default 80
          script: services/evil.js     # in the plugin directory
```

```js
const PAGE = file("services/evil.html");

function handle(req) {
  if (req.path === "/log") {
    log("from the guest:", req.body);
    return response("", { status: 204 });
  }
  return response(PAGE, { headers: { "Content-Type": "text/html; charset=utf-8" } });
}
```

| | |
|---|---|
| `handle(req)` | answers a request; not `async` |
| `req` | `method`, `host`, `url` (as sent, with the query), `path`, `query` (each parameter's first value), `headers` (names in lower case), `body` (text) |
| `response(body, { status, headers })` | what `handle` returns: `body` is a string, `status` 200 by default; a header can be a list, to send it more than once |
| `file(path)` | a text file of the plugin, by its path in the plugin directory; only outside `handle` |
| `log(...)` | prints to machbox's log |

- **Names** are as in [`dns`](#dns), and resolve to the gateway unless `dns` has them too. Services can share a port, told apart by the request's `Host`. Any `egress` works.
- **Only standard JavaScript**, in one file: no `import`, `require`, `fetch`, timers or `eval`. Each request loads the script again, so it keeps no state.
- **Limits**: 4 seconds and about 64 MiB of memory for a request, 1 MiB for its body, 4 MiB for the response and for the files a script reads. Text only, in UTF-8.
- **Errors**: a script that does not load, or has no `handle`, stops the run before the VM starts. One in `handle` gives the guest a 502 and is logged.
- Only `http`, not `https`; each response closes the connection.

### Publishing

Release a `.tar.gz` with `plugin.yml` and the built tools in one top-level directory. Name it `<repo>.tar.gz`, without the version, so that the [download](#download) link always gets the latest.

### Editor support

Map [`plugin.schema.json`](./plugin.schema.json) to `**/plugin.yml` (VS Code: `"yaml.schemas"`), or start the file with `# yaml-language-server: $schema=<path to it>`. Otherwise editors may take it for a Bukkit plugin and report a missing `main`.
