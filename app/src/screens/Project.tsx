import { FolderGit2, GitBranch, RefreshCw } from "lucide-react";
import { useState } from "react";
import { Button, Chip, Mosaic, SectionHeader, StatusSquare, type Tone } from "@portal/ui";
import type { Overlay } from "../App";
import { type FileState, type KeyInfo, machinesOf, type Model, type Project, type Status, ago, api, plural, shortPath } from "../api";
import { ActivityList } from "./Fleet";
import { CommandBox, Topbar } from "./common";

type Tab = "secrets" | "files" | "machines" | "history";

const fileTone: Record<FileState, Tone> = {
  synced: "ok",
  modified: "warn",
  behind: "warn",
  diverged: "warn",
  conflict: "danger",
  "not pulled": "empty",
  missing: "danger",
};

export function ProjectView({
  project: p,
  model,
  status,
  open,
  refresh,
}: {
  project: Project;
  model: Model;
  status: Status;
  open: (o: Overlay) => void;
  refresh: () => void;
}) {
  const [tab, setTab] = useState<Tab>("secrets");
  const files = p.files ?? [];
  const envFiles = files.filter((f) => f.keys && f.keys.length > 0);
  const [file, setFile] = useState<string | null>(null);
  const current = envFiles.find((f) => f.path === file) ?? envFiles[0];
  const machines = machinesOf(model);
  const synced = machines.filter((m) => p.sync[m.id]?.state === "synced").length;
  const there = machines.filter((m) => (p.sync[m.id]?.state ?? "none") !== "none").length;
  const checkouts = p.checkouts ?? [];
  const conflict = (model.conflicts ?? []).find((c) => c.project === p.id);
  const held = checkouts.some((c) => (c.files ?? []).some((f) => f.path === conflict?.path && f.held));
  const inject = status.mode === "inject";
  const access = p.access ?? [];
  // The checkout on this machine a key is kept in: the first with the file.
  const keepRoot = current && !inject ? checkouts.find((c) => (c.files ?? []).some((f) => f.path === current.path))?.root : undefined;
  const [keeping, setKeeping] = useState<string | null>(null);
  const [keepError, setKeepError] = useState<string | null>(null);
  const toggleKeep = async (k: KeyInfo, keep: boolean) => {
    if (!keepRoot || !current) return;
    setKeeping(k.key);
    setKeepError(null);
    try {
      await api.keep(keepRoot, current.path, [k.key], keep);
      refresh();
    } catch (e) {
      setKeepError(String(e instanceof Error ? e.message : e));
    } finally {
      setKeeping(null);
    }
  };

  return (
    <>
      <Topbar crumbs={["personal", "projects", p.name]}>
        <Button variant="ghost" icon={<RefreshCw size={13} />} onClick={refresh}>
          Sync now
        </Button>
      </Topbar>
      <div className="content project">
        <div className="heading">
          <h1 className="p-title">{p.name}</h1>
          <p className="p-desc">
            <span className="p-mono" style={{ color: "var(--text-3)" }}>{p.id}</span>
            <span className="dot-sep">·</span>
            synced on {synced} of {there}
          </p>
        </div>

        {conflict && (
          <button className="banner banner-danger" onClick={() => open({ kind: "conflict", ref: conflict })}>
            <Chip tone="danger">conflict</Chip>
            <span className="p-mono">{conflict.path}</span>
            <span className="p-secondary">
              {(conflict.keys ?? []).filter(Boolean).join(", ") || "whole file"} changed here and on another machine
              {held && ": kept this machine's value, the rest syncs"}
            </span>
            <span style={{ flex: 1 }} />
            <span className="p-secondary" style={{ color: "var(--text)" }}>Review →</span>
          </button>
        )}

        <div className="tabs" role="tablist">
          {(
            [
              ["secrets", "Secrets", p.secrets],
              ["files", "Files", files.length],
              ["machines", "Machines", access.length ? machines.filter((m) => access.includes(m.id)).length : there],
              ["history", "History", null],
            ] as const
          ).map(([id, label, n]) => (
            <button key={id} role="tab" aria-selected={tab === id} className={tab === id ? "tab tab-on" : "tab"} onClick={() => setTab(id)}>
              {label}
              {n !== null && <span className="p-label">{n}</span>}
            </button>
          ))}
        </div>

        <div className="project-body">
          <div className="project-main">
            {tab === "secrets" &&
              (current ? (
                <>
                  <div className="filebar">
                    {envFiles.map((f) => (
                      <button key={f.path} className={f.path === current.path ? "filechip filechip-on" : "filechip"} onClick={() => setFile(f.path)}>
                        {f.path}
                        <span className="p-label">{f.keys?.length}</span>
                      </button>
                    ))}
                    <span style={{ flex: 1 }} />
                    <span className="p-label">values hidden · use portal run or the file itself</span>
                  </div>
                  <div className="table">
                    <div className="table-head table-secrets">
                      <span className="p-label">key</span>
                      <span className="p-label">shared value</span>
                      <span className="p-label">own value on</span>
                      <span className="p-label" style={{ textAlign: "right" }}>last change</span>
                      <span />
                    </div>
                    {(current.keys ?? []).map((k) => {
                      const own = k.kept_by ?? [];
                      const here = own.includes(status.machine);
                      return (
                        <div key={k.key} className="table-row table-secrets secret-row">
                          <span className="p-mono" style={{ color: "var(--text)" }}>{k.key}</span>
                          <span className="p-mono" style={{ color: "var(--text-4)" }}>{k.masked}</span>
                          <span className="kept-cell">
                            {own.length === 0 ? (
                              <span className="p-label" style={{ color: "var(--text-5)" }}>—</span>
                            ) : (
                              own.map((m) => (
                                <span key={m} className={m === status.machine ? "kept-chip kept-chip-here" : "kept-chip"} title={`${m} keeps its own value for ${k.key}`}>
                                  {m === status.machine ? "this machine" : m}
                                </span>
                              ))
                            )}
                          </span>
                          <span className="p-label" style={{ textAlign: "right" }}>
                            {k.at && !k.at.startsWith("0001") ? `${ago(k.at)} · ${k.by}` : "—"}
                          </span>
                          <span style={{ textAlign: "right" }}>
                            {keepRoot && (
                              <button
                                className="link secret-action"
                                disabled={keeping !== null}
                                onClick={() => toggleKeep(k, !here)}
                                title={
                                  here
                                    ? `Take the shared value for ${k.key} on ${status.machine}`
                                    : `Keep ${status.machine}'s current value for ${k.key}: other machines' changes leave it alone, and edits to it here stay here`
                                }
                              >
                                {keeping === k.key ? "…" : here ? "Use shared" : "Keep own"}
                              </button>
                            )}
                          </span>
                        </div>
                      );
                    })}
                  </div>
                  {keepError && <p className="p-secondary" style={{ color: "var(--danger)", marginTop: 8 }}>{keepError}</p>}
                </>
              ) : (
                <div className="empty">
                  <span className="p-secondary">No env files in this project. Its files are listed under Files.</span>
                </div>
              ))}

            {tab === "files" && (
              <div className="table">
                <div className="table-head table-4">
                  <span className="p-label">file</span>
                  <span className="p-label">version</span>
                  <span className="p-label">on this machine</span>
                  <span className="p-label" style={{ textAlign: "right" }}>last change</span>
                </div>
                {files.map((f) => {
                  const local = checkouts.flatMap((c) => c.files ?? []).find((x) => x.path === f.path);
                  return (
                    <div key={f.path} className="table-row table-4">
                      <span className="p-mono" style={{ color: "var(--text)" }}>{f.path}</span>
                      <span className="p-label">v{f.version}</span>
                      <span className="state">
                        {inject ? (
                          <span className="p-label" style={{ color: "var(--agent)" }}>in vault · inject-only</span>
                        ) : local ? (
                          <>
                            <StatusSquare tone={fileTone[local.state]} />
                            <span className="p-label">
                              {local.state}
                              {local.unsent && !checkouts.find((c) => (c.files ?? []).includes(local))?.sends && " · not sent"}
                            </span>
                          </>
                        ) : (
                          <span className="p-label">no checkout</span>
                        )}
                      </span>
                      <span className="p-label" style={{ textAlign: "right" }}>
                        {ago(f.at)} · {f.by}
                      </span>
                    </div>
                  );
                })}
              </div>
            )}

            {tab === "machines" && (
              <div className="rows">
                {machines.map((m) => {
                  const reads = access.length === 0 || access.includes(m.id);
                  const c = p.sync[m.id] ?? { state: "none" as const };
                  const tone: Tone = !reads ? "empty" : c.state === "synced" ? "ok" : c.state === "behind" ? "warn" : c.state === "conflict" ? "danger" : "empty";
                  return (
                    <button key={m.id} className="row row-button" onClick={() => open({ kind: "machine", machine: m })}>
                      <StatusSquare tone={tone} />
                      <span style={{ fontWeight: 500, color: reads ? "var(--text)" : "var(--text-4)" }}>{m.name}</span>
                      {m.self && <span className="p-secondary">this machine</span>}
                      <span style={{ flex: 1 }} />
                      <span className="p-label" style={reads && c.state === "behind" ? { color: "var(--warn)" } : reads && c.state === "conflict" ? { color: "var(--danger)" } : undefined}>
                        {!reads ? "no access" : c.state === "behind" ? `${c.behind} behind` : c.state === "none" ? "reads it · no checkout" : c.state}
                      </span>
                      <span className="p-label row-more">{reads ? "manage →" : "give access →"}</span>
                    </button>
                  );
                })}
              </div>
            )}

            {tab === "history" && <ActivityList items={p.history ?? []} showProject={false} undone={refresh} />}
          </div>

          <aside className="project-side">
            <div>
              <div className="side-title">
                <span className="p-label">on this machine</span>
              </div>
              {checkouts.length === 0 ? (
                <p className="p-secondary">No checkout here.</p>
              ) : (
                checkouts.map((c) => {
                  const fs = c.files ?? [];
                  const worst = fs.find((f) => f.state === "conflict") ?? fs.find((f) => f.state !== "synced");
                  return (
                    <div key={c.root} className="side-row">
                      {c.root === checkouts[0].root ? <FolderGit2 size={13} color="var(--text-4)" /> : <GitBranch size={13} color="var(--text-4)" />}
                      <span className="p-mono side-path" title={c.root}>{shortPath(c.root)}</span>
                      <span style={{ flex: 1 }} />
                      {!c.sends && fs.some((f) => f.unsent) ? (
                        <span title="This checkout keeps its edits until you run portal push in it">
                          <Chip tone="warn">not sent</Chip>
                        </span>
                      ) : (
                        (status.activity ?? []).some((a) => a.action === "filled" && a.root === c.root) && <Chip tone="brand">auto-filled</Chip>
                      )}
                      <StatusSquare tone={worst ? fileTone[worst.state] : "ok"} />
                    </div>
                  );
                })
              )}
              {checkouts.some((c) => !c.sends && (c.files ?? []).some((f) => f.unsent)) && (
                <p className="p-secondary" style={{ marginTop: 8, whiteSpace: "normal" }}>
                  {status.role === "follower" ? "This machine is a follower: " : "Portal filled in this checkout, so "}
                  its edits stay here until you run <span className="p-mono">portal push</span> in it.
                </p>
              )}
              {checkouts.some((c) => c.warnings?.length) && (
                <p className="p-label" style={{ color: "var(--warn)", marginTop: 8, whiteSpace: "normal" }}>
                  {checkouts.flatMap((c) => c.warnings ?? [])[0]}
                </p>
              )}
            </div>

            <div>
              <SectionHeader index="▸" tone="agent" title="Run an agent with these secrets" />
              <div className="agent-panel">
                <Mosaic width={320} height={64} cell={16} palette="agent" seed={p.name.length * 7 + 3} />
                <div className="agent-command">
                  <CommandBox command="portal run -- claude" />
                </div>
              </div>
              <p className="p-secondary" style={{ whiteSpace: "normal", marginTop: 10 }}>
                Injected into that one process. Nothing touches disk, so it works on machines that only run agents.
              </p>
            </div>
            <p className="p-label">{plural(files.length, "file")} · {plural(p.secrets, "secret")} · end-to-end encrypted</p>
            <div className="danger-zone">
              <button className="link danger-link" onClick={() => open({ kind: "delete-project", project: p })}>
                Delete project…
              </button>
              <span className="p-secondary">Stops it syncing everywhere. Files on disk stay.</span>
            </div>
          </aside>
        </div>
      </div>
    </>
  );
}
