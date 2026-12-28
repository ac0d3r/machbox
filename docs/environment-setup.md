# Environment Setup

A baseline is a VM you set up once; every run starts from a copy of it.

> **Keep it free of anything personal.** Whatever a baseline holds, the code you run in it
> can read and use, as root. Do not sign in to any account in it, and install only what
> your plugins need.

## Linux

Download an **arm64** cloud image with cloud-init and systemd, raw or qcow2, not an
installer ISO. Tested: `server-cloudimg-arm64.img` of
[Ubuntu 26.04](https://cloud-images.ubuntu.com/releases/resolute/).

```bash
machbox vm import ubuntu-26.04-server-cloudimg-arm64.img ubuntu   # installs the guest agent
machbox vm setup ubuntu                                           # opens a terminal to install tools
```

The terminal has network access and `sudo`. Exit the shell to finish; closing the window
instead can lose the last changes.

## macOS

### 1. Create the VM

1. Create a macOS VM in [VirtualBuddy](https://github.com/insidegui/VirtualBuddy). Its Guest
   App is not needed:

   <img src="imgs/Disabled_VirtualBuddy_Guest_App.png" alt="Uncheck Guest App" width="350" />

2. Complete the macOS setup in the VM. Skip Apple ID, and create a local account with a
   password you use nowhere else: automatic login stores it in recoverable form.
3. Turn FileVault off in **System Settings → Privacy & Security → FileVault**: macOS
   refuses automatic login while it is on.

### 2. Disable SIP (Only if Your Plugins Need It)

Plugins that do, e.g. for EndpointSecurity or DTrace, have `requires: {sip: disabled}`.
Otherwise keep it on: some software behaves differently without it. You can have one
baseline of each kind.

1. In VirtualBuddy, enable **Boot in recovery mode** and start the VM.

   <img src="imgs/enable_Boot_in_recovery_mode.png" alt="Boot in recovery mode" width="300" />

2. In **Utilities → Terminal**, run `csrutil disable`, then restart normally.

### 3. Import It

```bash
machbox vm import /path/to/<vm>.vbvm <name>
```

In the VM window that opens:

1. In Finder, select `MachboxGuest` in the sidebar and open **Machbox Setup**.
2. Press **Install Agent…** and enter your password. It also turns on automatic login.
3. With SIP on, give the agent Full Disk Access, which it needs to read a run's files: press
   **Open in System Settings…**, drag `machbox-guest` into the list, then **Restart Agent…**.
   Repeat this after each agent update.
4. Install what your plugins need. Machbox Setup has a button for each of these:

   | Item | Feature |
   |------|---------|
   | Xcode Command Line Tools | `clt` |
   | Rosetta 2 | `rosetta` |
   | Computer name: "MacBook Pro" instead of "Virtual Machine" | — |
   | Unneeded macOS services: turn off | — |

   The last one turns off Siri, AirDrop, Spotlight, widgets, media analysis, automatic updates
   and [more](../guest-agent/macos/app/trim.sh) from the next boot, so runs have less in the
   background; `mdfind` then finds nothing. It also sets a plain wallpaper and, with SIP off,
   removes the Siri, Spotlight, dictionary and language assets, about 740 MB. Gatekeeper,
   XProtect and TCC stay on. To be able to go back, duplicate the baseline first. Apps that
   come with macOS cannot be removed: they are on its sealed, read-only system volume.

5. Once the host logs that setup checks passed, close the window to finish.

## AI Agents

Workflows with [proxies](./architecture.md#proxies) let an agent in the guest use an API
without its key. Install the agent in the baseline and point it at the proxy, with a
placeholder key, not a subscription login. For Claude Code, in `~/.zprofile` (macOS) or
`~/.profile` (Linux):

```sh
export ANTHROPIC_BASE_URL=http://machbox.internal
export ANTHROPIC_API_KEY=machbox
```

Start it once to get past its first-run screens; the name resolves only in runs, not
during setup. On the host, export the variable the proxy's `auth.env` names before
`machbox run`.

## Manage Baselines

```bash
machbox vm list                              # UUID, name, OS, agent, features
machbox vm setup <name>                      # update the agent, or install more tools
machbox vm setup --agent-only <name>         # Linux: only update the agent
machbox vm duplicate <name> <new-name>
machbox vm rename <name> --name <new-name>
machbox vm remove <name>                     # asks first (-y: don't ask)
```

- **Setup** changes the baseline itself, even if it then fails: duplicate it first to be
  able to go back. On macOS, open Machbox Setup in the VM window again; it shows
  **Update Agent…** if the agent is another build.
- **Duplicates** are instant and take no space until changed. They keep the machine
  identity: do not run one and its source at the same time.
- **[Features](./architecture.md#baselines)** are recorded when setup ends; `machbox run`
  picks a baseline that has those the plugin requires.
