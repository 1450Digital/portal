import { FolderPlus } from "lucide-react";
import { type ReactNode, useCallback, useEffect, useState } from "react";
import { Bone, Busy, Button, Chip, SectionHeader, Skeleton, StatusSquare, usePending } from "@portal/ui";
import type { Route } from "../App";
import { NotRunning, type Settings, type SettingsUpdate, ago, api, installAppUpdate, pickFolder, plural, tilde, useAppUpdate } from "../api";
import { Checkbox, CommandBox, Segmented, Topbar } from "./common";

const errText = (e: unknown) => String(e instanceof Error ? e.message : e);

/** This machine, the account, updates and the background service. */
export function SettingsView({ go }: { go: (r: Route) => void }) {
  const [s, setS] = useState<Settings | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const load = useCallback(async () => {
    try {
      setS(await api.settings());
      setLoadError(null);
    } catch (e) {
      // The window says when the daemon is away; what's here stays meanwhile.
      if (!(e instanceof NotRunning)) setLoadError(errText(e));
    }
  }, []);
  const loading = usePending(!s && !loadError);
  useEffect(() => {
    load();
    const t = setInterval(load, 5000);
    return () => clearInterval(t);
  }, [load]);

  return (
    <>
      <Topbar crumbs={["personal", "settings"]} />
      <div className="content settings">
        <div className="heading">
          <h1 className="p-title">Settings</h1>
          <p className="p-desc">This machine, your account, updates and the background service. Secrets never appear here.</p>
        </div>
        {loadError && <p className="p-secondary" style={{ color: "var(--danger)" }}>{loadError}</p>}
        {loading.on && <SettingsSkeleton shown={loading.shown} />}
        {s && !loading.on && (
          <>
            <Machine s={s} reload={load} />
            <Account s={s} go={go} />
            <Updates s={s} reload={load} />
            <Service s={s} />
            <Folders s={s} reload={load} />
            <section>
              <SectionHeader index="06" tone="brand" title="Something wrong?" />
              <div className="settings-rows">
                <Row label="check setup">
                  <span className="p-secondary settings-note">
                    Checks the install, keystore, relay, account, projects and daemon, and says what to fix. It changes nothing, and its report holds no
                    secret: paste it when asking for help.
                  </span>
                  <span className="settings-command">
                    <CommandBox command="portal doctor" />
                  </span>
                </Row>
              </div>
            </section>
          </>
        )}
      </div>
    </>
  );
}

/** Each section with its rows' labels; what the daemon has to say comes after. */
function SettingsSkeleton({ shown }: { shown: boolean }) {
  const sections: { title: string; hint?: string; rows: [label: string, width: number, note?: number][] }[] = [
    { title: "This machine", rows: [["name", 148], ["mode", 40, 420], ["edits made here", 396], ["new projects", 364], ["machine key", 180]] },
    { title: "Account", rows: [["account", 116], ["relay", 196], ["machines", 132], ["recovery kit", 40, 380]] },
    { title: "Updates", rows: [["version", 108, 160], ["automatic", 400]] },
    { title: "Background", rows: [["daemon", 56, 340], ["binary", 260], ["shell hook", 52, 360]] },
  ];
  return (
    <Skeleton label="Reading this machine's settings" shown={shown} className="skeleton-sections">
      {sections.map((sec, i) => (
        <section key={sec.title}>
          <SectionHeader index={`0${i + 1}`} tone="brand" title={sec.title} />
          <div className="settings-rows">
            {sec.rows.map(([label, width, note], j) => (
              <Row key={label} label={label}>
                <Bone w={width} at={i * 4 + j} />
                {note && <Bone w={note} at={i * 4 + j + 1} />}
              </Row>
            ))}
          </div>
        </section>
      ))}
    </Skeleton>
  );
}

function Row({ label, children, action }: { label: string; children: ReactNode; action?: ReactNode }) {
  return (
    <div className="settings-row">
      <span className="p-label settings-label">{label}</span>
      <div className="settings-value">{children}</div>
      {action && <div className="settings-action">{action}</div>}
    </div>
  );
}

function useAction(reload: () => void | Promise<void>): [string | null, string | null, (key: string, fn: () => Promise<unknown>) => Promise<boolean>] {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const run = async (key: string, fn: () => Promise<unknown>) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      await reload(); // busy until what's on screen is right
      return true;
    } catch (e) {
      setError(errText(e));
      return false;
    } finally {
      setBusy(null);
    }
  };
  return [busy, error, run];
}

function Machine({ s, reload }: { s: Settings; reload: () => Promise<void> }) {
  const m = s.machine;
  const [busy, error, run] = useAction(reload);
  const [confirm, setConfirm] = useState(false);
  const inject = m.mode === "inject";
  const follows = m.follows.length > 0;
  const role = inject || m.role === "follower" || (m.projects > 0 && m.follows.length === m.projects) ? "follower" : "source";
  return (
    <section>
      <SectionHeader index="01" tone="brand" title="This machine" />
      <div className="settings-rows">
        <Row label="name">
          <span style={{ fontWeight: 500 }}>{m.name}</span>
          <span className="p-label">{m.id.slice(0, 8)}</span>
        </Row>
        <Row label="mode">
          {inject ? <Chip tone="agent">inject-only</Chip> : <span className="kept-chip role-source">files</span>}
          <span className="p-secondary settings-note">
            {inject
              ? "Secrets never touch this machine's disk: commands get them through portal run."
              : "Portal writes each project's env files into its checkouts here and keeps them in sync."}
          </span>
        </Row>
        <Row
          label="edits made here"
          action={
            !inject && (
              <Segmented
                label="This machine's role"
                value={role}
                options={[
                  { value: "source", label: "send at once" },
                  { value: "follower", label: "wait for push" },
                ]}
                disabled={busy !== null || (role === "follower" && follows)}
                busy={busy === "role" && !confirm ? "source" : null}
                title={role === "follower" && follows ? "A follower can't make itself a source: do it from a machine that sends" : undefined}
                onChange={(v) => (v === "follower" ? setConfirm(true) : run("role", () => api.changeSettings({ role: "source" })))}
              />
            )
          }
        >
          <span className="p-secondary settings-note">
            {role === "source"
              ? "Go to your other machines as soon as they're saved. Right for a laptop."
              : `Stay here until you run portal push; everything else still arrives. Right for a VPS or an agent box.${
                  follows ? ` Follows in ${m.follows.join(", ")}: only a machine that sends can change that back.` : ""
                }`}
          </span>
        </Row>
        {confirm && (
          <Row label="">
            <span className="person-confirm settings-confirm">
              <span className="p-secondary">
                In {plural(m.projects, "project")} and every later one. Only a machine that sends can make this one send again.
              </span>
              <Button variant="ghost" onClick={() => setConfirm(false)} disabled={busy !== null}>
                Cancel
              </Button>
              <Button
                variant="primary"
                disabled={busy !== null}
                busy={busy === "role"}
                busyLabel="Changing…"
                onClick={async () => {
                  if (await run("role", () => api.changeSettings({ role: "follower" }))) setConfirm(false);
                }}
              >
                Make it a follower
              </Button>
            </span>
          </Row>
        )}
        <Row
          label="new projects"
          action={
            <Checkbox
              checked={m.new_projects}
              disabled={busy !== null}
              busy={busy === "new"}
              label="Gets every new project"
              onChange={(on) => run("new", () => api.setNewProjects(m.id, on))}
            />
          }
        >
          <span className="p-secondary settings-note">
            {m.new_projects ? "Gets every project you add, on any machine." : "Gets only the projects given to it, from their Machines tab."}{" "}
            Reads {plural(m.projects, "project")} now.
          </span>
        </Row>
        <Row label="machine key">
          <span className="p-secondary">{m.keystore || "unknown"}</span>
          <span className="p-label">never leaves this machine</span>
        </Row>
      </div>
      {error && <p className="p-secondary settings-error">{error}</p>}
    </section>
  );
}

function Account({ s, go }: { s: Settings; go: (r: Route) => void }) {
  const a = s.account;
  return (
    <section>
      <SectionHeader index="02" tone="brand" title="Account" />
      <div className="settings-rows">
        <Row label="account">
          <span className="p-mono" style={{ color: "var(--text-2)" }}>
            {a.id.slice(0, 16)}
          </span>
        </Row>
        <Row label="relay">
          <StatusSquare tone={a.offline ? "warn" : "ok"} />
          <span className="p-mono" style={{ color: "var(--text-2)" }}>
            {a.relay}
          </span>
          <span className="p-label" style={a.offline ? { color: "var(--warn)" } : undefined}>
            {a.offline ? "unreachable · working from the cache" : a.live ? "live" : "connected"}
          </span>
        </Row>
        <Row
          label="machines"
          action={
            <button className="link" onClick={() => go({ view: "fleet" })}>
              Fleet →
            </button>
          }
        >
          <span>{plural(a.machines, "machine")}</span>
          <span className="p-secondary">on this account</span>
        </Row>
        <Row label="recovery kit">
          {a.recovery_kit ? (
            <>
              <StatusSquare tone="ok" />
              <span>Made</span>
              <span className="p-label">{a.recovery_kit.slice(0, 8)}</span>
              <span className="p-secondary settings-note">
                With it, <span className="p-mono">portal recover</span> brings every project back if you lose all your machines.
              </span>
            </>
          ) : (
            <>
              <StatusSquare tone="warn" />
              <span style={{ color: "var(--warn)" }}>None</span>
              <span className="p-secondary settings-note">Lose every machine and your projects are gone. Make one in a terminal and keep it on paper:</span>
            </>
          )}
        </Row>
        {!a.recovery_kit && (
          <Row label="">
            <span className="settings-command">
              <CommandBox command="portal recovery-kit new" />
            </span>
          </Row>
        )}
      </div>
    </section>
  );
}

const managedNote: Record<NonNullable<SettingsUpdate["managed"]>, string> = {
  app: "This portal came with the Portal app and updates with it. The app checks every six hours and asks before it installs.",
  dev: "A development build: it doesn't check for releases.",
  readonly: "This portal can't replace its own binary (a package manager installed it?): update it the way you installed it.",
  foreground: "The daemon runs in a terminal, not as a service, so it doesn't update itself: portal daemon install runs it at login.",
};

function Updates({ s, reload }: { s: Settings; reload: () => void }) {
  const [upd, setUpd] = useState<SettingsUpdate | null>(null);
  const [busy, error, run] = useAction(reload);
  const u = { ...s.update, ...(upd ?? {}) };
  const appWaiting = useAppUpdate();
  const forApp = u.managed === "app";
  const installed = busy === null && upd && !upd.error && u.newer === false && upd.latest && upd.version !== s.update.version;
  return (
    <section>
      <SectionHeader index="03" tone={u.newer || (forApp && appWaiting) ? "warn" : "brand"} title="Updates" />
      <div className="settings-rows">
        <Row
          label="version"
          action={
            u.managed !== "dev" && (
              <>
                {forApp && appWaiting && (
                  <Button variant="primary" disabled={busy !== null} onClick={() => run("app", installAppUpdate)}>
                    {busy === "app" ? "Updating… Portal will reopen" : `Update Portal to ${appWaiting}`}
                  </Button>
                )}
                {u.newer && !u.managed && (
                  <Button variant="primary" disabled={busy !== null} onClick={() => run("install", async () => setUpd(await api.checkUpdate(true)))}>
                    {busy === "install" ? "Installing…" : `Install ${u.latest}`}
                  </Button>
                )}
                <Button variant="ghost" disabled={busy !== null} onClick={() => run("check", async () => setUpd(await api.checkUpdate()))}>
                  {busy === "check" ? "Checking…" : "Check now"}
                </Button>
              </>
            )
          }
        >
          <span className="p-mono" style={{ color: "var(--text)" }}>
            portal {u.version}
          </span>
          {forApp && appWaiting ? (
            <Chip tone="warn">{appWaiting} is ready</Chip>
          ) : u.newer ? (
            <Chip tone="warn">{u.latest} is out</Chip>
          ) : u.latest ? (
            <span className="p-label">the newest release{u.checked ? ` · checked ${ago(u.checked)} ago` : ""}</span>
          ) : null}
          {installed && <span className="p-secondary">Installed: the daemon is restarting.</span>}
        </Row>
        <Row
          label="automatic"
          action={
            <Checkbox
              checked={u.auto && !u.managed}
              disabled={busy !== null || !!u.managed}
              label="Install releases automatically"
              onChange={(on) => run("auto", () => api.changeSettings({ auto_update: on }))}
            />
          }
        >
          <span className="p-secondary settings-note">
            {u.managed
              ? managedNote[u.managed]
              : u.auto
                ? "The daemon checks every six hours and installs signed releases by itself."
                : "Off: run portal update, or Check now here, to update."}
          </span>
        </Row>
      </div>
      {(error || u.error) && <p className="p-secondary settings-error">{error || `Couldn't check: ${u.error}`}</p>}
    </section>
  );
}

function Service({ s }: { s: Settings }) {
  const v = s.service;
  return (
    <section>
      <SectionHeader index="04" tone="brand" title="Background" />
      <div className="settings-rows">
        <Row label="daemon">
          <StatusSquare tone="ok" />
          <span>Running</span>
          <span className="p-label">
            pid {v.pid} · up {ago(v.started)}
          </span>
          <span className="p-secondary settings-note">
            {v.service ? "As a service: it starts at login and restarts if it stops." : "In a terminal: it stops when that does."}
          </span>
        </Row>
        {!v.service && (
          <Row label="">
            <span className="settings-command">
              <CommandBox command="portal daemon install" />
            </span>
          </Row>
        )}
        <Row label="binary">
          <span className="p-mono settings-path" title={v.exe}>
            {tilde(v.exe)}
          </span>
        </Row>
        <Row label="shell hook">
          {v.hook_seen ? (
            <>
              <StatusSquare tone="ok" />
              <span>Set up</span>
              <span className="p-label">last asked {ago(v.hook_seen)} ago</span>
            </>
          ) : (
            <>
              <StatusSquare tone="empty" />
              <span className="p-secondary">Not heard from since the daemon started</span>
            </>
          )}
          <span className="p-secondary settings-note">Says in your terminal when a checkout you cd into needs you: a conflict, a held switch, a file Portal didn't write.</span>
        </Row>
        {!v.hook_seen && (
          <Row label="">
            <span className="settings-command">
              <CommandBox command={`echo 'eval "$(portal hook zsh)"' >> ~/.zshrc`} />
            </span>
          </Row>
        )}
      </div>
    </section>
  );
}

function Folders({ s, reload }: { s: Settings; reload: () => void }) {
  const [busy, error, run] = useAction(reload);
  const [typed, setTyped] = useState("");
  const [picking, setPicking] = useState(false); // the folder panel is open
  const inApp = typeof window !== "undefined" && !!window.__TAURI_INTERNALS__;
  const add = async (path: string) => {
    if (await run("add", () => api.addRoot(path))) setTyped("");
  };
  return (
    <section>
      <SectionHeader index="05" tone="brand" title="Folders" hint="where new clones are found" />
      <div className="settings-rows">
        {s.roots.length === 0 && (
          <Row label="watched">
            <span className="p-secondary">Only the folders around your checkouts, and your usual code folders on first run.</span>
          </Row>
        )}
        {s.roots.map((r) => (
          <Row
            key={r}
            label="watched"
            action={
              <button className="link danger-link" disabled={busy !== null} aria-busy={busy === r || undefined} onClick={() => run(r, () => api.removeRoot(r))}>
                <Busy on={busy === r} label="Removing…">
                  Stop watching
                </Busy>
              </button>
            }
          >
            <span className="p-mono settings-path" title={r}>
              {tilde(r)}
            </span>
          </Row>
        ))}
        <Row
          label=""
          action={
            inApp ? (
              <Button
                variant="ghost"
                icon={<FolderPlus size={13} />}
                disabled={busy !== null || picking}
                busy={busy === "add"}
                busyLabel="Looking for clones…"
                onClick={async () => {
                  setPicking(true);
                  const p = await pickFolder().catch(() => null);
                  setPicking(false);
                  if (p) add(p);
                }}
              >
                Watch a folder…
              </Button>
            ) : (
              <Button variant="ghost" disabled={busy !== null || !typed.trim()} busy={busy === "add"} busyLabel="Looking for clones…" onClick={() => add(typed.trim())}>
                Watch
              </Button>
            )
          }
        >
          {inApp ? (
            <span className="p-secondary settings-note">A clone of one of your projects appearing in a watched folder gets its env files at once.</span>
          ) : (
            <input
              className="input p-mono settings-input"
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && typed.trim() && add(typed.trim())}
              placeholder="/Users/you/code"
              spellCheck={false}
            />
          )}
        </Row>
        <Row label="portal's folder">
          <span className="p-mono settings-path" title={s.home}>
            {tilde(s.home)}
          </span>
          <span className="p-label">config, cache and logs; secrets stay encrypted</span>
        </Row>
      </div>
      {error && <p className="p-secondary settings-error">{error}</p>}
    </section>
  );
}
