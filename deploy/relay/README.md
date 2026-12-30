# Hosting a relay

The relay stores ciphertext, public keys and signed logs. It can't read a secret, but it decides who can sign up, and losing its data means everyone re-uploads their projects. Back up the `relay-data` volume.

## With Docker and Caddy

On a small VPS (1 vCPU and 1 GB is plenty for an alpha), with Docker installed, ports 80 and 443 open, and a DNS name pointing at it:

```bash
git clone https://github.com/1450Digital/portal && cd portal/deploy/relay
cp .env.example .env
# edit .env: RELAY_DOMAIN, and a token from `openssl rand -base64 32`
docker compose up -d
curl https://relay.example.com/healthz     # ok
```

Caddy gets and renews the TLS certificate. Clients refuse plain `http://` to anything but localhost.

## Inviting alpha testers

Each tester creates their own account, which needs the registration token. Send them [docs/ALPHA.md](../../docs/ALPHA.md), the tester guide, with the relay address; send the token apart, privately. In short:

**On a Mac:** download `Portal_*.dmg` from the [latest release](https://github.com/1450Digital/portal/releases/latest), drag Portal to Applications and open it. If macOS won't open an unsigned alpha build, run `xattr -dr com.apple.quarantine /Applications/Portal.app` once. The app asks for the relay address and the token, shows the recovery kit and starts Portal.

**On Linux or a server** (or a Mac without the app):

```bash
curl -fsSL https://github.com/1450Digital/portal/releases/latest/download/install.sh | sh
PORTAL_REGISTRATION_TOKEN=<token> portal login --relay https://relay.example.com
portal daemon install
```

They see their recovery kit once; ask them to keep it. Their other machines join with `portal join --relay https://relay.example.com` and need no token.

When something goes wrong, ask for the output of `portal doctor` from the machine in question. It names what's wrong and how to fix it, and holds no secret values.

To stop new sign-ups, change the token in `.env` and `docker compose up -d`. Existing accounts keep working.

## Without Docker

`portal relay` is the same binary as the CLI:

```bash
PORTAL_RELAY_REGISTRATION_TOKEN=… portal relay --addr 127.0.0.1:8740 --data /var/lib/portal-relay
```

Put any TLS reverse proxy in front, and add `--trust-proxy` if nothing but the proxy can reach the relay. Otherwise the relay takes everyone for the proxy: they share one limit on pairing (10 codes in 10 minutes), and whoever approves a machine sees the proxy's address instead of the machine's. The proxy has to add the client's address to `X-Forwarded-For`, as Caddy does by itself; if it sits behind another one (a CDN), the address is that one's. It must pass WebSocket upgrades and not time out long-lived connections (see the Caddyfile here).

## Updating

```bash
git pull
docker compose up -d --build
```

Build when you update: `compose.yaml` passes the relay flags (`--trust-proxy`) that an older image doesn't know, and it won't start with them.

## Backups

The data is one SQLite file, `relay.db`. The relay copies it while serving, every 6 hours, into the `relay-backups` volume, keeping the newest 28 (a week): `relay-20261215T090000Z.db` and so on. Its log says `backed up` each time, or `backup failed` and why.

Those copies sit on the same disk as the relay, so they don't survive losing the host.

### Off the host

The `offsite` service copies each backup to S3-compatible storage (Cloudflare R2, AWS S3, Backblaze B2…) within about an hour of it being made. To turn it on:

1. Make a **private** bucket, with another provider than the relay's host if you can.
2. Make a key for that bucket alone, that can read and write objects.
3. Fill in the `OFFSITE_` lines of `.env` (they're in `.env.example`) and uncomment `COMPOSE_PROFILES=offsite`.
4. Try it once, then leave it running:

```bash
docker compose run --rm offsite once    # ends with "offsite ok: relay-….db is in <bucket>"
docker compose up -d
```

It only adds files, and never writes over one. To keep them for a limited time, set a lifecycle rule on the bucket (90 days, say). The key can still delete and overwrite, so if the storage has object locking or versioning, turn it on: then someone who takes over the host can't destroy the copies too.

`docker compose logs offsite` says `offsite ok` or `offsite failed` and why. It fails too when the newest backup is over 8 hours old, since that means the relay stopped making them. Nobody reads logs, so set `OFFSITE_HEARTBEAT_URL` to a monitor that emails you when it stops hearing from it; expect a call every hour.

The copies hold only ciphertext, public keys and who shares with whom: no secret, but keep them private.

By hand instead:

```bash
docker compose cp relay:/backups ./relay-backups        # on the host
scp -r host:portal/deploy/relay/relay-backups .         # from your machine
```

### Restoring

To restore, stop the relay, put the copy (from the volume or the bucket) in place of `relay.db`, and start it again:

```bash
docker compose stop relay
docker compose cp ./relay-backups/relay-20261215T090000Z.db relay:/data/relay.db
docker compose start relay
```

A restore loses whatever reached the relay after that backup. Machines that synced any of it notice and stop syncing the projects concerned, with an error saying the relay has lost changes; their files on disk are untouched. Projects nobody changed since the backup carry on. Handing the relay back what it lost, from the machines that have it, isn't built yet, so restore only when the data is really gone.

Without Docker: `portal relay --backup-dir /var/backups/portal-relay` (`--backup-every`, `--backup-keep` to change the defaults).

## Uptime

`GET /healthz` answers `ok` when the relay and its database answer, and 503 otherwise. This repository's `uptime` workflow checks the hosted relay every 15 minutes; a failure emails whoever last changed its schedule. For your own relay, point any uptime service at `/healthz`.
