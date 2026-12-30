# Portal private alpha: getting started

Thanks for trying Portal. It keeps your env files in sync across your laptop, servers and agent boxes, and with teammates, end-to-end encrypted: the relay in the middle only ever holds ciphertext.

You'll get two things from us privately: the **relay address** (`https://…`) and a **registration token**. The token makes your account; keep it to yourself. Below, `<relay>` and `<token>` stand for them.

Fifteen minutes is enough for the first three steps.

## 1. Your first machine

**On a Mac:** download `Portal_*.dmg` from the [latest release](https://github.com/1450Digital/portal/releases/latest), drag Portal to Applications and open it. If macOS says it can't check the app, run this once and open it again:

```bash
xattr -dr com.apple.quarantine /Applications/Portal.app
```

Enter the relay address and the token, and choose **Create account**. The app shows your **recovery kit**: save it, then **Start Portal**. It runs in the background from then on and finds the env files in your projects. The app also puts the `portal` command in `~/.local/bin`.

**On Linux** (or a Mac without the app):

```bash
curl -fsSL https://github.com/1450Digital/portal/releases/latest/download/install.sh | sh
PORTAL_REGISTRATION_TOKEN=<token> portal login --relay <relay> --name my-laptop
portal daemon install
```

Either way you see your **recovery kit** once. Save it in your password manager: it's the only way back to your projects if you lose every machine. Never paste it into a chat, an issue or a repo.

## 2. Put a project on Portal

In a git repository with a `.env` (or `.env.local`, `.dev.vars`, …):

```bash
portal init       # finds the env files git doesn't track, and sends them
portal status
```

Portal adds each file to `.gitignore` if it wasn't there, so it never ends up in a commit. On a Mac the app does the same from its import screen.

## 3. Add another machine

**Another Mac:** install the app there, choose **It's on another machine of mine** and enter the relay address. It shows a code to enter on your first machine, under **Add machine**.

**A server, or a Linux laptop:**

```bash
curl -fsSL https://github.com/1450Digital/portal/releases/latest/download/install.sh | sh -s -- --relay <relay>
```

It shows a code like `7-guitar-ocean`. On your first machine run `portal approve 7-guitar-ocean` (or use **Add machine** in the app). No token needed: it joins your account.

In a clone of the project there, `portal pull` writes the files, and `portal daemon install` keeps them in sync. A machine set up this way is a **follower**: it receives every change, and keeps its own edits until you run `portal push` there. Leave `--relay` as the only argument to get exactly that; add `--source` for a laptop that should send its edits too, or `--inject-only` for a box that should never have secrets on disk (it uses `portal run -- <command>`).

In a container, or on a system without systemd, `portal daemon install` can't set up a service: run `portal daemon run` as the container's command or under your own supervisor.

## 4. Use it

- Edit `.env` on your laptop: within seconds the other machines have it.
- `portal run -- claude` (or any command) runs it with the project's secrets set, nothing written to disk.
- When two machines change the same key, only that key waits: `portal status` says which, `portal resolve .env` settles it.
- `portal keep PORT` keeps a key to this machine. `portal log` and `portal undo` show and take back changes.
- `eval "$(portal hook zsh)"` in `~/.zshrc` flags problems when you `cd` into a project.

The [README](../README.md) covers teams, environments (production values on `main`), agents and lost machines.

## 5. Bring a teammate (optional)

In the project, `portal team invite --as "Your Name"` shows a code. Your teammate installs Portal and runs `portal team accept <code> --relay <relay> --as "Their Name"`: that makes their account, no token needed. Your edits reach them when you run `portal share`.

## What to expect

This is an alpha, and nobody outside the project has reviewed its cryptography yet. Keep another copy of anything you can't afford to lose. Things we know:

- **macOS and Linux only**, on Apple silicon, Intel, arm64 and amd64. No Windows yet.
- Builds may not be notarised by Apple yet (the `xattr` step above).
- **Updates.** The Mac app looks for a new release every six hours and asks before it installs: click **Update to …** in Portal's menu-bar menu, or open Settings → Updates, where **Check now** looks right away. The `portal` command that came with the app updates with it. Installed with `install.sh` instead, Portal updates itself when it runs as a service, and `portal update` does it by hand.
- If the relay ever had to be restored from a backup, machines that synced since that backup stop syncing the projects concerned, with an error that says so. Your files stay as they are. Tell us if you see it.

## When something's off

Run this on the machine in question:

```bash
portal doctor
```

It names what's wrong and how to fix it. Send us its output with what you did and what you expected, in an issue on [GitHub](https://github.com/1450Digital/portal/issues) or directly. It holds no secret values; never send us the contents of an env file or your recovery kit.

## Stopping

`portal daemon uninstall` stops syncing on a machine, and `portal device revoke <machine>` removes one from your account (its projects move to new keys). Your files on disk stay as they are. `portal delete` in a project stops it syncing on every machine; its encrypted history stays on the relay, which can't read it.
