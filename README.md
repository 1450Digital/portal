# Portal

**Your dev environment, on every machine.**

Portal keeps env files, secrets and agent config in sync across every machine your agents run on (laptops, VPSs, CI runners) and across teammates. It's as easy as Tailscale and end-to-end encrypted.

- Product and architecture: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- Design system (v2 "Vision"): [docs/DESIGN.md](docs/DESIGN.md)

Status: **M0, foundation.** Nothing syncs yet.

## Layout

```
cmd/portal/     CLI + daemon + relay entrypoint (one Go binary)
internal/       Go packages (cli, version; crypto, sync, … land per milestone)
ui/             @portal/ui: v2 design tokens + React components
app/            Tauri v2 desktop app (tray + window)
docs/           architecture and design
```

## Develop

Requirements: Go 1.27+, Rust stable (via rustup), Node 24+.

```bash
make            # lint + test + build → bin/portal
make cross      # static binaries for darwin/linux × arm64/amd64 → dist/
npm install     # JS workspaces (ui, app)
make app-dev    # desktop app with hot reload
```

## Try it

```bash
./bin/portal relay --dev                          # terminal 1: a local relay

cd ~/code/your-repo                               # terminal 2: your laptop
portal login --relay http://127.0.0.1:8740
portal init                                       # finds untracked .env files

# another machine (or another PORTAL_HOME on this one):
portal join --relay http://127.0.0.1:8740 --inject-only    # shows a code like 7-guitar-ocean
# back on the laptop:
portal approve 7-guitar-ocean

portal run -- claude                              # on the new machine: secrets injected, nothing on disk
```

Leave out `--inject-only` to get files on disk instead (`portal pull`). A fresh server can install and join in one line:

```bash
curl -fsSL <release-url>/install.sh | sh -s -- --relay https://relay.example.com --inject-only
```

Day to day: `portal status`, `portal push`, `portal pull` (merges `.env` key by key), `portal resolve .env`.

Or let the daemon do it:

```bash
portal daemon install        # launchd on macOS, systemd on Linux; syncs live, fills new worktrees
portal daemon status
eval "$(portal hook zsh)"    # in ~/.zshrc: flags conflicts when you cd into a project
```

## Desktop app

The app is a window and a tray over the daemon: Fleet (projects × machines sync map), each project's files and key names (values masked), approving a `portal join`, resolving conflicts, and importing the env files already on your machine.

```bash
portal daemon install          # the app shows what the daemon sees
cd app && npm run tauri dev    # or: npm run dev, then open http://localhost:1420 (proxied to the daemon)
```

## Relay

Run a local relay (stores only ciphertext; open registration, loopback only):

```bash
./bin/portal relay --dev
```

Self-host: set `PORTAL_RELAY_REGISTRATION_TOKEN`, run `portal relay --addr :8740`, and put it behind TLS. The wire format and relay API are specified in [docs/PROTOCOL.md](docs/PROTOCOL.md).
