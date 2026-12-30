# Machbox

**Machbox** — run plugin workflows in macOS and Linux sandboxes for automated analysis and research.

## System Requirements

- **Apple Silicon Mac**
- **macOS 13+**

## Download

```bash
brew install ac0d3r/tap/machbox
```

Prebuilt Apple Silicon binaries are also on the [GitHub Releases](https://github.com/ac0d3r/machbox/releases) page.

```bash
curl -L -o machbox https://github.com/ac0d3r/machbox/releases/latest/download/machbox-darwin-arm64
chmod +x machbox
```

> The release binary is ad-hoc signed, macOS Gatekeeper will block it until you remove the quarantine attribute with `xattr -d com.apple.quarantine`.

## Build from Source

- Go 1.27+
- Xcode, for the macOS SDK, `swiftc`, `codesign`, and `hdiutil`

```bash
git clone https://github.com/ac0d3r/machbox.git
cd machbox
make build
```

The compiled binary will be at `bin/machbox`.

## Quick Start

```bash
machbox vm import /path/to/<vm>.vbvm base     # once: import a VirtualBuddy VM, then run Machbox Setup in it
curl -fL https://github.com/ac0d3r/machbox-malware/releases/latest/download/machbox-malware.tar.gz | tar xz
machbox run ./machbox-malware                 # list its workflows
```

For Linux guests, import an arm64 cloud image instead: `machbox vm import <image> ubuntu` ([more](./docs/environment-setup.md#linux)).

## Usage

- [Environment Setup](./docs/environment-setup.md): prepare and import a baseline: a VirtualBuddy VM or a Linux cloud image.
- [Plugins](./docs/plugins.md): download, run and write plugins.
- [Architecture](./docs/architecture.md): how baselines, runs, the guest agent, plugins and the network work.

## Plugins

- [machbox-malware](https://github.com/ac0d3r/machbox-malware): macOS malware analysis.
- [machbox-re](https://github.com/ac0d3r/machbox-re): reverse engineering with an AI agent.

## Acknowledgments

- https://github.com/Code-Hex/vz
- https://github.com/insidegui/VirtualBuddy
- https://github.com/containers/gvisor-tap-vsock
