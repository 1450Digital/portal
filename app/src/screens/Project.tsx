import { FolderGit2, GitBranch, RefreshCw } from "lucide-react";
import { useState } from "react";
import { Button, Chip, Mosaic, SectionHeader, StatusSquare, type Tone } from "@portal/ui";
import type { Overlay } from "../App";
import { type FileState, type KeyInfo, type Member, machinesOf, type Model, type Project, type Status, type TeamClash, type TeamInvite, ago, api, plural, shortPath } from "../api";
import { ActivityList } from "./Fleet";
import { CommandBox, Segmented, Topbar } from "./common";

type Tab = "secrets" | "files" | "machines" | "people" | "history";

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
  const pol = p.policy;
  const followers = pol?.followers ?? [];
  const settlers = pol?.settlers ?? [];
  const sources = machines.filter((m) => (access.length === 0 || access.includes(m.id)) && !followers.includes(m.id) && !m.kit);
  const [ruleBusy, setRuleBusy] = useState(false);
  const [ruleError, setRuleError] = useState<string | null>(null);
  const setSettlers = async (ids: string[]) => {
    setRuleBusy(true);
    setRuleError(null);
    try {
      await api.setSettlers(p.vault_id, ids);
      refresh();
    } catch (e) {
      setRuleError(String(e instanceof Error ? e.message : e));
    } finally {
      setRuleBusy(false);
    }
  };
  const team = p.team;
  // Keys a teammate changed since get their own banner (clashes below).
  const clashed = new Set((team?.clashes ?? []).filter((c) => !c.machine).map((c) => `${c.path}:${c.key}`));
  const unshared = Object.entries(team?.unshared ?? {});
  const unsharedKeys = unshared.flatMap(([f, ks]) => ks.filter((k) => !clashed.has(`${f}:${k}`)).map((k) => k || f));
  const [sharing, setSharing] = useState(false);
  const [shareError, setShareError] = useState<string | null>(null);
  const share = async () => {
    setSharing(true);
    setShareError(null);
    try {
      await api.share(p.vault_id);
      refresh();
    } catch (e) {
      setShareError(String(e instanceof Error ? e.message : e));
    } finally {
      setSharing(false);
    }
  };
  // Keys a teammate changed while this account, or this machine, had its own value.
  const selfId = machines.find((m) => m.self)?.id;
  const clashes = (team?.clashes ?? []).filter((c) => !c.machine || c.machine === selfId);
  const [settling, setSettling] = useState<string | null>(null);
  const settle = async (c: TeamClash, side: "mine" | "theirs" | "keep" | "drop") => {
    const name = c.key || c.path;
    setSettling(`${c.path}:${c.key}:${side}`);
    setShareError(null);
    try {
      if (side === "mine" || side === "theirs") {
        await api.share(p.vault_id, [name], { [side]: [name] });
      } else {
        const root = checkouts.find((co) => (co.files ?? []).some((f) => f.path === c.path))?.root;
        if (!root) throw new Error(`${c.path} has no checkout on this machine`);
        await api.keep(root, c.path, [c.key], side === "keep");
      }
      refresh();
    } catch (e) {
      setShareError(String(e instanceof Error ? e.message : e));
    } finally {
      setSettling(null);
    }
  };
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
      <Topbar crumbs={[team && (team.members.length > 0 || !team.mine) ? "team" : "personal", "projects", p.name]}>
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
            {team && !team.mine && (
              <>
                <span className="dot-sep">·</span>
                {team.owner_name || "a teammate"}'s project, you're a {team.role}
              </>
            )}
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

        {team?.manages && (team.requests?.length ?? 0) > 0 && tab !== "people" && (
          <button className="banner banner-warn banner-share banner-link" onClick={() => setTab("people")}>
            <Chip tone="warn">asking to join</Chip>
            <span className="p-secondary banner-text">
              {team.requests!.map((r) => r.name).join(", ")} {team.requests!.length === 1 ? "is" : "are"} asking for this project
            </span>
            <span className="p-secondary" style={{ color: "var(--text)" }}>Review →</span>
          </button>
        )}

        {clashes.map((c) => {
          const name = c.key || c.path;
          const busy = settling?.startsWith(`${c.path}:${c.key}:`) ?? false;
          return (
            <div key={`${c.path}:${c.key}:${c.machine ?? ""}`} className="banner banner-warn banner-share">
              <Chip tone="warn">changed by the team</Chip>
              <span className="p-mono">{name}</span>
              <span className="p-secondary banner-text">
                {c.by} changed it for the team; {c.machine ? "this machine keeps its own" : "yours isn't shared"}
              </span>
              {c.machine ? (
                <>
                  <Button variant="ghost" onClick={() => settle(c, "keep")} disabled={busy}>
                    Keep mine
                  </Button>
                  <Button variant="primary" onClick={() => settle(c, "drop")} disabled={busy}>
                    Use theirs
                  </Button>
                </>
              ) : (
                <>
                  <Button variant="ghost" onClick={() => settle(c, "theirs")} disabled={busy}>
                    Use theirs
                  </Button>
                  {team?.role !== "reader" && (
                    <Button variant="primary" onClick={() => settle(c, "mine")} disabled={busy}>
                      Share mine
                    </Button>
                  )}
                </>
              )}
            </div>
          );
        })}

        {unsharedKeys.length > 0 && (
          <div className="banner banner-warn banner-share">
            <Chip tone="warn">not shared</Chip>
            <span className="p-mono">{unsharedKeys.slice(0, 4).join(", ")}{unsharedKeys.length > 4 ? ` +${unsharedKeys.length - 4}` : ""}</span>
            <span className="p-secondary">
              {team?.role === "reader"
                ? "your own values: as a reader, they stay on your machines"
                : `${unsharedKeys.length === 1 ? "is" : "are"} on your machines, not the team's yet`}
            </span>
            <span style={{ flex: 1 }} />
            {team?.role !== "reader" && (
              <Button variant="primary" onClick={share} disabled={sharing}>
                {sharing ? "Sharing…" : "Share with the team"}
              </Button>
            )}
          </div>
        )}
        {shareError && <p className="p-secondary" style={{ color: "var(--danger)" }}>{shareError}</p>}

        <div className="tabs" role="tablist">
          {(
            [
              ["secrets", "Secrets", p.secrets],
              ["files", "Files", files.length],
              ["machines", "Machines", access.length ? machines.filter((m) => access.includes(m.id)).length : there],
              ["people", "People", (team?.members.length ?? 0) + 1],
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
              <>
              <div className="rules">
                <div className="rules-row">
                  <span className="p-label">settles conflicts</span>
                  <Segmented
                    label="Who settles conflicts with their own value"
                    value={settlers.length === 0 ? "all" : "chosen"}
                    options={[
                      { value: "all", label: "every source" },
                      { value: "chosen", label: "only chosen" },
                    ]}
                    disabled={!pol?.admin || ruleBusy}
                    title={!pol?.admin ? "This machine follows here, so it can't change who settles" : undefined}
                    onChange={(v) => setSettlers(v === "all" ? [] : [(sources.find((m) => m.self) ?? sources[0])?.id].filter((x): x is string => !!x))}
                  />
                  <span className="p-secondary rules-note">
                    {settlers.length === 0
                      ? "Any machine that sends can settle a conflict with its own value."
                      : "Others take the shared value, or keep theirs on that machine."}
                  </span>
                </div>
                {settlers.length > 0 && (
                  <div className="rules-row">
                    <span className="p-label" />
                    <span className="kept-cell">
                      {sources.map((m) => {
                        const on = settlers.includes(m.id);
                        return (
                          <button
                            key={m.id}
                            className={on ? "kept-chip kept-chip-here chip-button" : "kept-chip chip-button"}
                            aria-pressed={on}
                            disabled={!pol?.admin || ruleBusy || (on && settlers.length === 1)}
                            onClick={() => setSettlers(on ? settlers.filter((x) => x !== m.id) : [...settlers, m.id])}
                          >
                            {m.name}
                          </button>
                        );
                      })}
                    </span>
                  </div>
                )}
                <p className="p-label rules-foot">
                  {pol?.set_by ? `rules set by ${pol.set_by}${pol.set_at ? ` · ${ago(pol.set_at)} ago` : ""}` : "default rules"}
                  {!pol?.admin && " · this machine follows here, so it can't change them"}
                </p>
                {(pol?.ignored ?? 0) > 0 && (
                  <p className="p-secondary" style={{ color: "var(--danger)" }}>
                    Ignored {plural(pol!.ignored!, "change")} a follower made to these rules without the right to. See History.
                  </p>
                )}
                {ruleError && <p className="p-secondary" style={{ color: "var(--danger)" }}>{ruleError}</p>}
              </div>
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
                      {reads && !m.kit && (
                        <span className={followers.includes(m.id) ? "kept-chip" : "kept-chip role-source"}>{followers.includes(m.id) ? "follows" : "sends"}</span>
                      )}
                      {reads && settlers.includes(m.id) && <span className="kept-chip kept-chip-here">settles</span>}
                      <span style={{ flex: 1 }} />
                      <span className="p-label" style={reads && c.state === "behind" ? { color: "var(--warn)" } : reads && c.state === "conflict" ? { color: "var(--danger)" } : undefined}>
                        {!reads ? "no access" : c.state === "behind" ? `${c.behind} behind` : c.state === "none" ? "reads it · no checkout" : c.state}
                      </span>
                      <span className="p-label row-more">{reads ? "manage →" : "give access →"}</span>
                    </button>
                  );
                })}
              </div>
              </>
            )}

            {tab === "people" && <People project={p} refresh={refresh} />}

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
            {(!team || team.mine) && (
              <div className="danger-zone">
                <button className="link danger-link" onClick={() => open({ kind: "delete-project", project: p })}>
                  Delete project…
                </button>
                <span className="p-secondary">Stops it syncing everywhere. Files on disk stay.</span>
              </div>
            )}
          </aside>
        </div>
      </div>
    </>
  );
}

/** Who the project is shared with (T1). The owner changes roles and removes
 * people here; inviting needs a code exchange, so it starts in a terminal. */
function People({ project: p, refresh }: { project: Project; refresh: () => void }) {
  const team = p.team;
  const members = team?.members ?? [];
  const mine = !team || team.mine;
  const manages = !team || team.manages;
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const [removed, setRemoved] = useState<{ name: string; readable: string[] } | null>(null);
  const run = async (key: string, fn: () => Promise<unknown>) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      refresh();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setBusy(null);
    }
  };
  const change = (m: Member, c: { role?: Member["role"]; remove?: boolean }) =>
    run(m.account, async () => {
      const res = await api.setMember(p.vault_id, m.account, c);
      if (c.remove) setRemoved({ name: m.name, readable: res.readable ?? [] });
      setRemoving(null);
    });
  const roles: { value: Member["role"]; label: string }[] = [
    ...(mine ? [{ value: "admin" as const, label: "admin" }] : []),
    { value: "writer", label: "writer" },
    { value: "reader", label: "reader" },
  ];
  const requests = team?.requests ?? [];
  return (
    <>
      <div className="rows">
        <div className="row">
          <span className="person-mark">{(team?.owner_name || "you").slice(0, 1).toUpperCase()}</span>
          <span style={{ fontWeight: 500 }}>{mine ? `${team?.owner_name || "You"}` : team?.owner_name || "Owner"}</span>
          {mine && <span className="p-secondary">you</span>}
          <span style={{ flex: 1 }} />
          <span className="kept-chip kept-chip-here">owner</span>
        </div>
        {members.map((m) => {
          // The owner manages everyone; an admin, writers and readers.
          const canChange = manages && m.account !== team?.me && (mine || m.role !== "admin");
          return (
            <div key={m.account} className="row">
              <span className="person-mark">{m.name.slice(0, 1).toUpperCase()}</span>
              <span style={{ fontWeight: 500 }}>{m.name}</span>
              {m.account === team?.me && <span className="p-secondary">you</span>}
              <span className="p-label">{m.account.slice(0, 8)}</span>
              <span style={{ flex: 1 }} />
              {canChange && removing === m.account ? (
                <span className="person-confirm">
                  <span className="p-secondary">New key; {m.service ? "it keeps" : "they keep"} what {m.service ? "it" : "they"} read.</span>
                  <Button variant="ghost" onClick={() => setRemoving(null)} disabled={busy === m.account}>
                    Cancel
                  </Button>
                  <Button variant="danger" onClick={() => change(m, { remove: true })} disabled={busy === m.account}>
                    {busy === m.account ? "Removing…" : `Remove ${m.name}`}
                  </Button>
                </span>
              ) : (
                <>
                  {canChange && !m.service ? (
                    <Segmented
                      label={`${m.name}'s role`}
                      value={m.role}
                      options={roles}
                      disabled={busy === m.account}
                      onChange={(role) => change(m, { role })}
                    />
                  ) : (
                    <span className={m.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{m.service ? "service" : m.role}</span>
                  )}
                  {canChange && (
                    <button className="link danger-link" onClick={() => setRemoving(m.account)}>
                      Remove…
                    </button>
                  )}
                </>
              )}
            </div>
          );
        })}
      </div>
      {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
      {removed && (
        <p className="p-secondary people-note" style={{ color: "var(--warn)" }}>
          {removed.name} is out, and the project has a new key.
          {removed.readable.length > 0 && ` They could read ${removed.readable.join(", ")}: change ${removed.readable.length === 1 ? "it where it's" : "them where they're"} issued.`}
        </p>
      )}
      {manages && requests.length > 0 && (
        <div className="people-section">
          <SectionHeader index="?" tone="warn" title="Asking to join" />
          <div className="rows">
            {requests.map((r) => (
              <div key={r.account} className="row">
                <span className="person-mark">{r.name.slice(0, 1).toUpperCase()}</span>
                <span style={{ fontWeight: 500 }}>{r.name}</span>
                <span className="p-label">{r.account.slice(0, 8)}</span>
                <span className="p-secondary">{ago(r.at)}</span>
                <span style={{ flex: 1 }} />
                <Button variant="ghost" onClick={() => run(r.account, () => api.answer(p.vault_id, r.account, { decline: true }))} disabled={busy === r.account}>
                  Not now
                </Button>
                <Button variant="ghost" onClick={() => run(r.account, () => api.answer(p.vault_id, r.account, { role: "reader" }))} disabled={busy === r.account}>
                  Let in as reader
                </Button>
                <Button variant="primary" onClick={() => run(r.account, () => api.answer(p.vault_id, r.account, { role: "writer" }))} disabled={busy === r.account}>
                  Let in as writer
                </Button>
              </div>
            ))}
          </div>
        </div>
      )}
      {manages ? (
        <Invite project={p} invite={team?.invite} refresh={refresh} />
      ) : (
        <p className="p-secondary people-note">
          {team?.owner_name || "The owner"} manages who is in this project.
          {team?.role === "writer" ? " Your edits reach your own machines at once, and the team when you share them." : " As a reader, your edits stay on your machines."}
        </p>
      )}
    </>
  );
}

function Invite({ project: p, invite, refresh }: { project: Project; invite?: TeamInvite; refresh: () => void }) {
  const [kind, setKind] = useState<"writer" | "reader" | "service">("writer");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [started, setStarted] = useState<TeamInvite | null>(null);
  // The model follows the invite; until the next sync, the reply has it.
  const inv = invite ?? started ?? undefined;
  const start = async () => {
    setBusy(true);
    setError(null);
    try {
      setStarted(await api.invite(p.vault_id, kind === "service" ? "reader" : kind, kind === "service"));
      refresh();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setBusy(false);
    }
  };
  const cancel = async () => {
    setStarted(null);
    await api.cancelInvite(p.vault_id).catch(() => undefined);
    refresh();
  };
  const command = inv ? `portal team accept ${inv.code} --relay ${inv.relay}${inv.service ? " --yes" : ""}` : "";
  return (
    <div className="people-invite">
      <SectionHeader index="+" tone="brand" title="Invite someone" />
      {inv?.state === "waiting" ? (
        <>
          <div className="invite-code p-mono">{inv.code}</div>
          <p className="p-secondary people-note">
            {inv.service
              ? "On the machine (a CI runner, an agent box), with Portal installed and no account, run:"
              : "Send this to your teammate. They run it on their machine; it makes them a Portal account if they have none:"}
          </p>
          <CommandBox command={command} wrap />
          <div className="invite-wait">
            <span className="p-secondary">
              Waiting for {inv.service ? "the machine" : "them"} as a {inv.service ? "team-owned reader" : inv.role}. The code works once, until{" "}
              {new Date(inv.expires).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}.
            </span>
            <span style={{ flex: 1 }} />
            <Button variant="ghost" onClick={cancel}>
              Cancel
            </Button>
          </div>
        </>
      ) : (
        <>
          {inv?.state === "joined" && <p className="p-secondary people-note" style={{ color: "var(--ok)" }}>{inv.member} joined as a {inv.service ? "team-owned reader" : inv.role}.</p>}
          {inv?.state === "failed" && <p className="p-secondary people-note" style={{ color: "var(--warn)" }}>The invite ended: {inv.error}.</p>}
          <p className="p-secondary people-note">
            Writers share edits with the team; readers only receive. A service machine is a CI runner or agent box the team owns: it reads
            without secrets on its disk. Everyone reads the project from when they join, never its history or your machines' own values.
          </p>
          <div className="invite-wait">
            <Segmented
              label="Invite as"
              value={kind}
              options={[
                { value: "writer", label: "writer" },
                { value: "reader", label: "reader" },
                { value: "service", label: "service machine" },
              ]}
              onChange={setKind}
            />
            <Button variant="primary" onClick={start} disabled={busy}>
              {busy ? "Starting…" : "Create invite code"}
            </Button>
          </div>
          {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
        </>
      )}
    </div>
  );
}
