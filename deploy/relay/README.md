# Hosting a relay

The relay stores ciphertext, public keys and signed logs. It can't read a secret, but it decides who can sign up, and losing its data means everyone re-uploads their projects. Back up the `relay-data` volume.

## With Docker and Caddy

On a small VPS (1 vCPU and 1 GB is plenty for an alpha), with Docker installed, ports 80 and 443 open, and a DNS name pointing at it:

```bash
git clone https://github.com/mohamed-aalabou/portal && cd portal/deploy/relay
cp .env.example .env
# edit .env: RELAY_DOMAIN, and a token from `openssl rand -base64 32`
docker compose up -d
curl https://relay.example.com/healthz     # ok
```

Caddy gets and renews the TLS certificate. Clients refuse plain `http://` to anything but localhost.

## Inviting alpha testers

Each tester creates their own account, which needs the registration token. Send it to them privately, with the steps for their machine.

**On a Mac:** download `Portal_*.dmg` from the [latest release](https://github.com/mohamed-aalabou/portal/releases/latest), drag Portal to Applications and open it. The app puts `portal` in `~/.local/bin` and shows the sign-in command. If macOS won't open an unsigned alpha build, run `xattr -dr com.apple.quarantine /Applications/Portal.app` once. Then, in a terminal:

```bash
PORTAL_REGISTRATION_TOKEN=<token> portal login --relay https://relay.example.com
```

and click **Start Portal** in the app.

**On Linux or a server** (or a Mac without the app):

```bash
curl -fsSL https://github.com/mohamed-aalabou/portal/releases/latest/download/install.sh | sh
PORTAL_REGISTRATION_TOKEN=<token> portal login --relay https://relay.example.com
portal daemon install
```

`portal login` prints their recovery kit; ask them to keep it. Their other machines join with `portal join --relay https://relay.example.com` and need no token.

When something goes wrong, ask for the output of `portal doctor` from the machine in question. It names what's wrong and how to fix it, and holds no secret values.

To stop new sign-ups, change the token in `.env` and `docker compose up -d`. Existing accounts keep working.

## Without Docker

`portal relay` is the same binary as the CLI:

```bash
PORTAL_RELAY_REGISTRATION_TOKEN=… portal relay --addr 127.0.0.1:8740 --data /var/lib/portal-relay
```

Put any TLS reverse proxy in front. It must pass WebSocket upgrades and not time out long-lived connections (see the Caddyfile here).

## Backups

The data is one SQLite file, `relay.db`, in the volume. Copy it while the relay runs with `sqlite3 relay.db ".backup backup.db"`, or stop the container and copy the file.
