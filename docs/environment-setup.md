# Environment Setup

Only needs to be done once. After setup, the imported baseline can be reused for every run.

This is about macOS guests, except for the next section.

## Import a Linux Cloud Image

Download a cloud image for **arm64** with cloud-init and systemd, raw or qcow2 (tested:
[Ubuntu 26.04](https://cloud-images.ubuntu.com/releases/resolute/), the
`server-cloudimg-arm64.img` file; not an installer ISO), and import it:

```bash
machbox vm import ubuntu-26.04-server-cloudimg-arm64.img ubuntu
```

It installs the guest agent by itself, without a window. Workflows run in it if their
plugin has `requires: {os: linux}`.

To install the tools your plugins need:

```bash
machbox vm setup ubuntu
```

It updates the agent, then opens a terminal in the guest, with network access, as the
image's user (`ubuntu`, who can use `sudo`). Exit the shell to finish: what you installed
is then in every run. Closing the terminal window instead can lose the last changes.

## Create a Base VM with VirtualBuddy

1. Open [VirtualBuddy](https://github.com/insidegui/VirtualBuddy) and create a new macOS VM.

   Optionally, uncheck "Enable VirtualBuddy Guest App" during creation: Machbox
   does not use it.

   <img src="imgs/Disabled_VirtualBuddy_Guest_App.png" alt="Uncheck Guest App" width="350" />

2. Complete the macOS setup inside the VM (region, account, etc.).

> **Keep the baseline free of anything personal.** Every run starts from it, so
> whatever it holds is readable by the code you run, which gets root.
>
> - Create a local account with a password you use nowhere else: automatic login
>   (below) stores it in the guest in recoverable form.
> - Skip Apple ID / iCloud sign-in, and do not sign in to any other account or
>   service inside the VM.

## Turn FileVault Off in the Guest VM

Samples run as the logged-in user in a real GUI session, so the guest has to log
in automatically on every boot (runs are headless). macOS refuses automatic login
while FileVault is on: turn it off in **System Settings → Privacy & Security →
FileVault**. Machbox Setup then enables automatic login (below).

## Disable SIP in the Guest VM (if your plugins need it)

Plugins state whether they need SIP (System Integrity Protection) off, e.g. for
EndpointSecurity or DTrace (`requires: {sip: disabled}` in `plugin.yml`); `machbox
vm list` shows `sip-disabled` in the `FEATURES` column of baselines that have it off,
and `machbox run` picks a baseline that fits.
Keeping SIP on is more realistic: some software checks `csrutil status` and
behaves differently when SIP is off. You can keep one baseline of each kind.

1. In VirtualBuddy, enable **Boot in recovery mode** for the VM.

   <img src="imgs/enable_Boot_in_recovery_mode.png" alt="Boot in recovery mode" width="300" />

2. Start the VM and open **Utilities → Terminal** from the menu bar.

3. Run:

   ```bash
   csrutil disable
   ```

4. Restart the VM normally.

## Import and Run Machbox Setup

On the host, run the command below. It opens the VM window:

```bash
machbox vm import /path/to/<vm>.vbvm <name>
```

In the VM window:

1. Open Finder, select `MachboxGuest` from the sidebar and open **Machbox Setup**.
   It runs from that disk and leaves no app in the baseline.
2. Press **Install Agent…** and enter your account password. Machbox Setup installs the
   guest agent as root and turns on automatic login: macOS needs the password to log
   in by itself, and stores it in recoverable form. With FileVault on, automatic login
   is impossible and Machbox Setup says so; turn FileVault off (see above) and install
   again.
3. With SIP on, give the agent Full Disk Access (see below).
4. When the host logs that setup checks passed, the baseline is usable. Set up what
   your plugins need from the optional list (below), then close the VM window to
   finish the import.

> Everything in a baseline is visible to, and usable by, what you run in it. Set up
> only what your plugins need, or keep separate baselines for separate purposes.

### Full Disk Access for the Agent (SIP On)

With SIP on, the agent needs Full Disk Access to read the share (the run's inputs and
plugin files). In Machbox Setup, press **Open in System Settings…**, drag
`machbox-guest` into the list, then **Restart Agent…**. Updating the agent drops the
grant: grant it again.

### Optional Items

Machbox checks these and never installs them; each has a button to start on it:

| Item | Feature | How |
|------|---------|-----|
| Xcode Command Line Tools | `clt` | Apple's installer (`xcode-select --install`) |
| Rosetta 2 | `rosetta` | `softwareupdate --install-rosetta`, which asks for your password |
| Computer name | — | `scutil --set` renames the computer, which asks for your password |

machbox records what is in place when the window closes, as the baseline's
[features](./architecture.md#baselines).

Computer name renames "<user>'s Virtual Machine" to "<user>'s MacBook Pro" (the Mac
with the guest's chip). It is only the name: the guest's tools still report a VM.

### AI Agents

Workflows with `proxies` ([how they work](./architecture.md#proxies)) give the
guest a name such as `http://machbox.internal`, which forwards to the workflow's
provider and adds the API key on the host. Configure each agent you install as its
own documentation says for a custom API endpoint: the base URL it would use for the
provider, with the proxy's `host` as the host, and any placeholder API key (not a
subscription login). For Claude Code, e.g. in `~/.zprofile`, or `~/.profile` on Linux
(attach sessions run a login shell):

```sh
export ANTHROPIC_BASE_URL=http://machbox.internal
export ANTHROPIC_API_KEY=machbox
```

The name resolves only in those runs, not during setup. Run each agent once in the
baseline to get past its first-run screens. On the host, export the variable
each proxy's `auth.env` names before `machbox run`.

## Update the Agent or Change the Tools of a Baseline

To install a new agent after a Machbox release, or set up more later, run:

```bash
machbox vm setup <uuid-or-name>
```

It changes the baseline itself, even if it then fails: to be able to go back,
[duplicate the baseline](#duplicate-a-baseline) first.

Linux: it opens a terminal, [as above](#import-a-linux-cloud-image); with `--agent-only`
it just updates the agent.

macOS: in the VM window, open Machbox Setup again as above: it shows **Update Agent…**
when the installed agent is another build, and asks for the password again, which also
refreshes automatic login.

`machbox vm import`, `machbox vm setup` and `machbox vm list` print each baseline's
agent version and [features](./architecture.md#baselines), recorded when the setup
ended. `machbox run` only picks baselines that have the features a plugin
requires.

## Duplicate a Baseline

To keep one clean baseline and a variant with more tools, copy it and configure the
copy:

```bash
machbox vm duplicate <uuid-or-name> <new-name>
machbox vm setup <new-name>
```

The copy is an APFS clone: it is instant and takes no extra space until the two
diverge. It keeps the source's machine identity, which an installed macOS needs to
boot, so do not run the source and the copy at the same time. While `machbox vm
setup` or `machbox vm remove` is using a baseline, it cannot be duplicated or run.

## Manage Baselines

```bash
machbox vm list                                   # UUID, name, OS, agent, features
machbox vm rename <uuid-or-name> --name <new-name>
machbox vm remove <uuid-or-name>                  # asks first (-y: don't ask)
```
