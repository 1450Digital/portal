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

Run a local relay (stores only ciphertext; open registration, loopback only):

```bash
./bin/portal relay --dev
```

Self-host: set `PORTAL_RELAY_REGISTRATION_TOKEN`, run `portal relay --addr :8740`, and put it behind TLS. The wire format and relay API are specified in [docs/PROTOCOL.md](docs/PROTOCOL.md).
