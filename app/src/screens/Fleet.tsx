import { Laptop, Plus, Server, SlidersHorizontal } from "lucide-react";
import { useState } from "react";
import { Bone, Busy, Button, SectionHeader, Skeleton, StatusSquare, type Tone } from "@portal/ui";
import type { Overlay, Route } from "../App";
import { type Cell, type FileChange, type Model, type Status, ago, api, changeKeys, hasKit, machineOnline, machinesOf, plural, shortProject } from "../api";
import { CommandBox, Stat, StatBone, SyncButton, Topbar } from "./common";

const cellTone: Record<Cell["state"], Tone> = { synced: "ok", behind: "warn", conflict: "danger", none: "empty" };

export function Fleet({
  status,
  model,
  go,
  open,
  refresh,
}: {
  status: Status;
  model: Model;
  go: (r: Route) => void;
  open: (o: Overlay) => void;
  refresh: () => Promise<void>;
}) {
  const machines = machinesOf(model);
  const projects = model.projects ?? [];
  const conflicts = model.conflicts ?? [];
  const seen = (m: { last_seen?: string }) => !!m.last_seen && !m.last_seen.startsWith("0001");
  const online = machines.filter(machineOnline);
  const offline = machines.filter((m) => !machineOnline(m) && seen(m));
  const fresh = machines.filter((m) => !machineOnline(m) && !seen(m));
  const machinesNote = [
    `${online.length} online`,
    offline.length > 0 && `${offline.length} offline ${ago(offline[0].last_seen)}`,
    fresh.length > 0 && `${fresh.length} not synced yet`,
    machines.some((m) => m.older) && `${machines.filter((m) => m.older).length} on an older portal`,
  ]
    .filter(Boolean)
    .join(" · ");
  const secrets = projects.reduce((n, p) => n + p.secrets, 0);
  const relayHost = (() => {
    try {
      return new URL(status.relay).host;
    } catch {
      return status.relay;
    }
  })();

  return (
    <>
      <Topbar crumbs={["personal", "fleet"]}>
        <SyncButton sync={refresh} />
        <Button icon={<Plus size={14} />} onClick={() => open({ kind: "add-machine" })}>
          Add machine
        </Button>
      </Topbar>
      <div className="content">
        <div className="heading">
          <h1 className="p-title">Fleet</h1>
          <p className="p-desc">Every machine your agents run on, and whether it matches the others.</p>
        </div>

        {model.built && !hasKit(model) && (
          <div className="banner banner-warn">
            <StatusSquare tone="warn" />
            <span style={{ fontWeight: 500 }}>No recovery kit</span>
            <span className="p-secondary">If every machine is lost, so are your secrets. Make a paper key and keep it offline.</span>
            <span style={{ flex: 1 }} />
            <span style={{ width: 260 }}>
              <CommandBox command="portal recovery-kit new" />
            </span>
          </div>
        )}

        <div className="stats">
          <Stat
            label="machines"
            value={machines.length}
            note={machinesNote}
          />
          <Stat label="secrets" value={secrets} note={`across ${plural(projects.length, "project")}`} />
          <Stat
            label="last sync"
            value={status.offline ? "—" : ago(status.last_sync)}
            note={status.offline ? "relay unreachable, using cache" : `relay · ${relayHost}`}
          />
          {conflicts.length > 0 ? (
            <Stat
              label="conflicts"
              value={conflicts.length}
              tone="danger"
              note={`${shortProject(conflicts[0].project)}/${conflicts[0].path}  Review →`}
              onNote={() => open({ kind: "conflict", ref: conflicts[0] })}
            />
          ) : (
            <Stat label="conflicts" value={0} note="all clear" />
          )}
        </div>

        <section>
          <SectionHeader
            index="01"
            tone="ok"
            title="Sync map"
            hint="projects × machines"
            right={
              <span className="legend">
                <span><StatusSquare tone="ok" /> synced</span>
                <span><StatusSquare tone="warn" /> behind</span>
                <span><StatusSquare tone="danger" /> conflict</span>
                <span><StatusSquare tone="empty" /> not there</span>
              </span>
            }
          />
          {projects.length === 0 ? (
            <div className="empty">
              <span className="p-secondary">No projects yet.</span>
              <button className="link p-secondary" onClick={() => open({ kind: "import" })}>
                Import env files from this Mac →
              </button>
            </div>
          ) : (
            <div className="syncmap" style={{ gridTemplateColumns: `minmax(200px, 1.4fr) repeat(${machines.length}, minmax(120px, 1fr))` }}>
              <div className="syncmap-head" />
              {machines.map((m) => (
                <div key={m.id} className="syncmap-head syncmap-machine">
                  <button className="syncmap-machine-name machine-open" style={{ width: "100%", paddingRight: 8 }} onClick={() => open({ kind: "machine", machine: m })} title={`${m.name}: projects and access`}>
                    {m.self ? <Laptop size={13} /> : <Server size={13} />}
                    <span style={{ color: machineOnline(m) ? "var(--text)" : "var(--text-4)" }}>{m.name}</span>
                    <SlidersHorizontal size={12} className="machine-menu" />
                  </button>
                  <span className="p-label">
                    {m.self ? (status.role === "follower" ? "this machine · follower" : "this machine") : machineOnline(m) ? `seen ${ago(m.last_seen)} ago` : m.last_seen && !m.last_seen.startsWith("0001") ? `offline ${ago(m.last_seen)}` : "not synced yet"}
                    {m.new_projects === false && " · chosen projects"}
                    {m.older && <span style={{ color: "var(--warn)" }}> · older portal</span>}
                  </span>
                </div>
              ))}
              {projects.map((p) => (
                <Row key={p.vault_id}>
                  <button className="syncmap-project" onClick={() => go({ view: "project", id: p.id })}>
                    <span style={{ fontWeight: 500 }}>{p.name}</span>
                    <span className="p-label">
                      {plural(p.files?.length ?? 0, "file")} · {plural(p.secrets, "secret")}
                    </span>
                  </button>
                  {machines.map((m) => {
                    const c = p.sync[m.id] ?? { state: "none" };
                    const conflict = m.self ? conflicts.find((x) => x.project === p.id) : undefined;
                    return (
                      <div key={m.id} className="syncmap-cell">
                        <StatusSquare tone={cellTone[c.state]} size={14} />
                        {c.state === "behind" && <span className="p-label" style={{ color: "var(--warn)" }}>{c.behind} behind</span>}
                        {c.state === "conflict" && (
                          <button
                            className="p-label link"
                            style={{ color: "var(--danger)" }}
                            onClick={() => conflict && open({ kind: "conflict", ref: conflict })}
                          >
                            conflict
                          </button>
                        )}
                      </div>
                    );
                  })}
                </Row>
              ))}
            </div>
          )}
        </section>

        <section>
          <SectionHeader index="02" tone="agent" title="Activity" hint={status.live ? "live" : "every minute"} />
          <ActivityList items={(model.history ?? []).slice(0, 8)} />
        </section>
      </div>
    </>
  );
}

/** The fleet before the daemon's first sync: no telling how many machines or projects yet. */
export function FleetSkeleton({ shown }: { shown: boolean }) {
  return (
    <>
      <Topbar crumbs={["personal", "fleet"]} />
      <div className="content">
        <div className="heading">
          <h1 className="p-title">Fleet</h1>
          <p className="p-desc">Every machine your agents run on, and whether it matches the others.</p>
        </div>
        <Skeleton label="Loading machines and projects" shown={shown} className="skeleton-sections">
          <div className="stats">
            {["machines", "secrets", "last sync", "conflicts"].map((l, i) => (
              <StatBone key={l} label={l} at={i * 2} note={[112, 92, 124, 60][i]} />
            ))}
          </div>
          <section>
            <SectionHeader index="01" tone="ok" title="Sync map" hint="projects × machines" />
            <div className="syncmap" style={{ gridTemplateColumns: "minmax(200px, 1.4fr) repeat(2, minmax(120px, 1fr))" }}>
              <div className="syncmap-head" />
              {[84, 60].map((w, i) => (
                <div key={w} className="syncmap-head syncmap-machine">
                  <Bone w={w} at={i + 1} />
                  <Bone w={w + 12} line={14} at={i + 2} />
                </div>
              ))}
              {[100, 124, 88].map((w, r) => (
                <Row key={w}>
                  <div className="syncmap-project" style={{ cursor: "default" }}>
                    <Bone w={w} at={r * 2} />
                    <Bone w={116} line={14} at={r * 2 + 1} />
                  </div>
                  {[0, 1].map((c) => (
                    <div key={c} className="syncmap-cell">
                      <Bone w={16} rows={4} at={r * 2 + c + 2} />
                    </div>
                  ))}
                </Row>
              ))}
            </div>
          </section>
          <section>
            <SectionHeader index="02" tone="agent" title="Activity" />
            <div className="rows">
              {[148, 116, 172, 132].map((w, i) => (
                <div key={w} className="row">
                  <span className="row-time">
                    <Bone w={20} at={i * 2} />
                  </span>
                  <Bone w={8} at={i * 2 + 1} />
                  <Bone w={w} at={i * 2 + 1} />
                  <span style={{ flex: 1 }} />
                  <Bone w={76} at={i * 2 + 4} />
                </div>
              ))}
            </div>
          </section>
        </Skeleton>
      </div>
    </>
  );
}

function Row({ children }: { children: React.ReactNode }) {
  return <>{children}</>;
}

export function changeTone(c: FileChange): Tone {
  if (c.op === "delete" || (c.removed?.length ?? 0) > 0) return "danger";
  if ((c.changed?.length ?? 0) > 0) return "warn";
  return "ok";
}

export function describe(c: FileChange): { subject: string; verb: string } {
  if (c.policy) {
    const p = c.policy;
    const parts: string[] = [];
    if (p.followers?.length) parts.push(`${p.followers.join(", ")} made ${p.followers.length === 1 ? "a follower" : "followers"}`);
    if (p.sources?.length) parts.push(`${p.sources.join(", ")} made ${p.sources.length === 1 ? "a source" : "sources"}`);
    if (p.settlers_changed) parts.push(p.settlers?.length ? `only ${p.settlers.join(", ")} ${p.settlers.length === 1 ? "settles" : "settle"} conflicts` : "every source settles conflicts");
    const what = parts.join("; ") || "rules unchanged";
    return p.ignored ? { subject: "rules", verb: `ignored: a follower can't change them (${what})` } : { subject: "rules", verb: what };
  }
  if (c.machine) {
    const keys = changeKeys(c);
    const subject = keys.length === 1 ? keys[0] : `${keys[0]} +${keys.length - 1}`;
    const verb = c.added?.length ? "kept as its own" : c.removed?.length ? "back to the shared value" : "its own value changed";
    return { subject, verb: `${verb} in ${c.path}` };
  }
  if (c.op === "delete") return { subject: c.path, verb: "deleted" };
  const keys = changeKeys(c);
  if (keys.length === 0) return { subject: c.path, verb: "updated" };
  const verb = c.added?.length && !c.changed?.length && !c.removed?.length ? "added" : c.removed?.length && !c.added?.length && !c.changed?.length ? "removed" : "changed";
  const subject = keys.length === 1 ? keys[0] : `${keys[0]} +${keys.length - 1}`;
  return { subject, verb: `${verb} in ${c.path}` };
}

/**
 * Changes, newest first. A change to a shared file can be undone: the undo
 * takes it back out of the newest version and keeps everything since.
 */
export function ActivityList({ items, showProject = true, undone }: { items: FileChange[]; showProject?: boolean; undone?: () => void }) {
  const [busy, setBusy] = useState<string | null>(null);
  const [result, setResult] = useState<{ id: string; text: string; error?: boolean } | null>(null);
  if (items.length === 0) return <div className="empty"><span className="p-secondary">Nothing has changed yet.</span></div>;
  const undo = async (c: FileChange, id: string) => {
    setBusy(id);
    setResult(null);
    try {
      const r = await api.undo(c.vault_id, c.seq);
      setResult({ id, text: `Undone${r.keys?.length ? `: ${r.keys.join(", ")} back as before` : ""}. Undo the undo to redo.` });
      undone?.();
    } catch (e) {
      setResult({ id, text: String(e instanceof Error ? e.message : e), error: true });
    } finally {
      setBusy(null);
    }
  };
  return (
    <div className="rows">
      {items.map((c) => {
        const d = describe(c);
        const id = `${c.vault_id}-${c.seq}`;
        return (
          <div key={id} className="activity-item">
            <div className="row activity-row">
              <span className="p-label row-time">{ago(c.at)}</span>
              <StatusSquare tone={c.policy ? (c.policy.ignored ? "danger" : "empty") : c.machine ? "brand" : changeTone(c)} />
              <span className="p-mono">{d.subject}</span>
              <span className="p-secondary">
                {d.verb}
                {showProject && <> · {c.project}{c.env && ` (${c.env})`}</>}
              </span>
              <span style={{ flex: 1 }} />
              {!c.machine && !c.policy && (
                <button className="link activity-undo" onClick={() => undo(c, id)} disabled={busy !== null} aria-busy={busy === id || undefined} title="Take this change back, keeping later ones">
                  <Busy on={busy === id} label="Undoing…">
                    Undo
                  </Busy>
                </button>
              )}
              <span className="p-label">{c.by}</span>
            </div>
            {result?.id === id && (
              <div className={result.error ? "activity-note activity-note-error" : "activity-note"}>{result.text}</div>
            )}
          </div>
        );
      })}
    </div>
  );
}
