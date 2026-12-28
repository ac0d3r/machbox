# Plugins

A plugin bundles tools and workflows in `plugin.yml`; `machbox run` executes one workflow in a disposable VM.

## Install

```sh
machbox plugin install https://github.com/user/machbox-plugin                  # latest release
machbox plugin install https://github.com/user/machbox-plugin --version v0.1.0 # a given release
```

Plugins go to `~/.machbox/plugins/<owner>/<repo>/`; `--force` reinstalls one. The download is checked against GitHub's SHA-256 digest, if there is one.

Commands take `owner/repo`, or the plugin's name if only one installed plugin has it:

```sh
machbox plugin list
REPO                 NAME     VERSION
user/machbox-plugin  example  0.1.0
```

## Run

```sh
machbox run example                       # list its workflows
machbox run example analyze --help        # a workflow's inputs
machbox run example analyze ./sample.zip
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

`<plugin>` can also be a directory, which wins over an installed plugin of that name: `machbox run ./machbox-plugin analyze ./sample.zip`.

To change an installed plugin, e.g. a workflow's `network`, edit its `plugin.yml`; `plugin update` replaces the edits.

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

## Update and remove

```sh
machbox plugin update user/machbox-plugin   # to the latest release, if its tag changed
machbox plugin remove user/machbox-plugin
```

## Writing a plugin

A plugin is a directory with a `plugin.yml` and the tools its workflows run in the guest. Working examples: `testdata/plugins/demo` and, for Linux, `demo-linux`.

```yaml
manifest_version: 1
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

### Proxies

`proxies` let the guest use an API whose key stays on the host ([how it works](./architecture.md#proxies)):

```yaml
workflows:
  explore:
    network: gateway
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

- They need `network: gateway`, with any `egress`.
- `host` is `machbox.internal` or `<name>.machbox.internal`. The guest uses `http`, and its clients must be pointed there, in the baseline ([AI Agents](./environment-setup.md#ai-agents)) or with a step's `env`.
- `upstream` must be `https` with `auth`, unless it is on the host. Redirects are not followed.
- Only API keys work, not subscription logins such as Claude Pro or ChatGPT.
- **Check the `proxies` of a plugin you did not write**: they decide which host variables go where.

### Publishing

A GitHub release needs a `.tar.gz` asset, named `<repo>.tar.gz` if there are several, with `plugin.yml` and the built tools at its root or in one top-level directory. Links are refused.

### Editor support

Map [`plugin.schema.json`](./plugin.schema.json) to `**/plugin.yml` (VS Code: `"yaml.schemas"`), or start the file with `# yaml-language-server: $schema=<path to it>`. Otherwise editors may take it for a Bukkit plugin and report a missing `main`.
