import { FolderGit2, GitBranch, Lock } from "lucide-react";
import { useState } from "react";
import { Busy, Button, Chip, Mosaic, Pixels, SectionHeader, StatusSquare, Waiting, type Tone } from "@portal/ui";
import type { Overlay, Route } from "../App";
import {
  type Checkout,
  DEV,
  type EnvView,
  type FileState,
  type KeyInfo,
  type Member,
  machinesOf,
  type Model,
  type Project,
  type Status,
  type TeamClash,
  type TeamInvite,
  ago,
  api,
  envOf,
  envTone,
  type MirrorStatus,
  plural,
  shortPath,
} from "../api";
import { ActivityList } from "./Fleet";
import { Checkbox, CommandBox, Segmented, SyncButton, Topbar } from "./common";
import { OlderNote } from "./Team";
import { Reads } from "./TeamDialogs";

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
  go,
  open,
  refresh,
}: {
  project: Project;
  model: Model;
  status: Status;
  go: (r: Route) => void;
  open: (o: Overlay) => void;
  refresh: () => Promise<void>;
}) {
  const [tab, setTab] = useState<Tab>("secrets");
  // The environment shown: at first the one this machine's checkout has.
  const allCheckouts = p.checkouts ?? [];
  const envs = p.envs;
  const hasEnvs = (envs?.list.length ?? 0) > 1;
  const [envName, setEnvName] = useState<string>(() => (allCheckouts[0] ? envOf(allCheckouts[0]) : DEV));
  const ev: EnvView | undefined = envs?.list.find((e) => e.name === envName) ?? envs?.list[0];
  const env = ev?.name ?? DEV;
  // The project as the chosen environment has it: development is the project itself.
  const v: Project = ev?.view ?? { ...p, checkouts: hasEnvs ? allCheckouts.filter((c) => envOf(c) === DEV) : allCheckouts };
  const locked = ev?.locked;
  const files = v.files ?? [];
  const envFiles = files.filter((f) => f.keys && f.keys.length > 0);
  const [file, setFile] = useState<string | null>(null);
  const current = envFiles.find((f) => f.path === file) ?? envFiles[0];
  const machines = machinesOf(model);
  const synced = machines.filter((m) => v.sync[m.id]?.state === "synced").length;
  const there = machines.filter((m) => (v.sync[m.id]?.state ?? "none") !== "none").length;
  const checkouts = v.checkouts ?? [];
  const conflict = (model.conflicts ?? []).find((c) => c.project === p.id);
  const held = checkouts.some((c) => (c.files ?? []).some((f) => f.path === conflict?.path && f.held));
  const inject = status.mode === "inject";
  const access = v.access ?? [];
  // The checkout on this machine a key is kept in: the first with the file.
  const keepRoot = current && !inject ? checkouts.find((c) => (c.files ?? []).some((f) => f.path === current.path))?.root : undefined;
  const pol = v.policy;
  const followers = pol?.followers ?? [];
  const settlers = pol?.settlers ?? [];
  const sources = machines.filter((m) => (access.length === 0 || access.includes(m.id)) && !followers.includes(m.id) && !m.kit);
  // What is being changed to: "all", "chosen", or a machine's ID.
  const [ruleBusy, setRuleBusy] = useState<string | null>(null);
  const [ruleError, setRuleError] = useState<string | null>(null);
  const setSettlers = async (ids: string[], what: string) => {
    setRuleBusy(what);
    setRuleError(null);
    try {
      await api.setSettlers(v.vault_id, ids);
      await refresh(); // busy until what's on screen is right, here and below
    } catch (e) {
      setRuleError(String(e instanceof Error ? e.message : e));
    } finally {
      setRuleBusy(null);
    }
  };
  const team = v.team;
  const projectTeam = p.team;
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
      await api.share(v.vault_id);
      await refresh();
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
        await api.share(v.vault_id, [name], { [side]: [name] });
      } else {
        const root = checkouts.find((co) => (co.files ?? []).some((f) => f.path === c.path))?.root;
        if (!root) throw new Error(`${c.path} has no checkout on this machine`);
        await api.keep(root, c.path, [c.key], side === "keep");
      }
      await refresh();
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
      await refresh();
    } catch (e) {
      setKeepError(String(e instanceof Error ? e.message : e));
    } finally {
      setKeeping(null);
    }
  };

  return (
    <>
      <Topbar crumbs={[projectTeam && (projectTeam.members.length > 0 || projectTeam.teams?.length || !projectTeam.mine) ? "team" : "personal", "projects", p.name, ...(hasEnvs ? [env] : [])]}>
        <SyncButton sync={refresh} />
      </Topbar>
      <div className="content project">
        <div className="heading">
          <h1 className="p-title">{p.name}</h1>
          <p className="p-desc">
            <span className="p-mono" style={{ color: "var(--text-3)" }}>{p.id}</span>
            <span className="dot-sep">·</span>
            {locked ? `${env} isn't readable here` : `synced on ${synced} of ${there}`}
            {projectTeam && !projectTeam.mine && (
              <>
                <span className="dot-sep">·</span>
                {projectTeam.owner_name || "a teammate"}'s project, you're a {projectTeam.role}
              </>
            )}
          </p>
        </div>

        {envs && (hasEnvs || envs.adds) && <Environments project={p} current={env} choose={setEnvName} refresh={refresh} />}

        {ev?.view && (ev.copied?.length ?? 0) > 0 && (
          <div className="banner banner-warn banner-share">
            <Chip tone="warn">copied</Chip>
            <span className="p-mono">
              {ev.copied!.slice(0, 4).join(", ")}
              {ev.copied!.length > 4 ? ` +${ev.copied!.length - 4}` : ""}
            </span>
            <span className="p-secondary banner-text">
              {ev.copied!.length === 1 ? "still has" : `${ev.copied!.length} keys still have`} {ev.from}'s values
              {ev.view.team?.role === "reader" ? (
                "."
              ) : (
                <>
                  . Change {ev.copied!.length === 1 ? "it" : "them"} in a checkout on {env}, or with <span className="p-mono">portal env edit {env}</span>.
                </>
              )}
            </span>
          </div>
        )}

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
          const doing = (side: string) => settling === `${c.path}:${c.key}:${side}`;
          return (
            <div key={`${c.path}:${c.key}:${c.machine ?? ""}`} className="banner banner-warn banner-share">
              <Chip tone="warn">changed by the team</Chip>
              <span className="p-mono">{name}</span>
              <span className="p-secondary banner-text">
                {c.by} changed it for the team; {c.machine ? "this machine keeps its own" : "yours isn't shared"}
              </span>
              {c.machine ? (
                <>
                  <Button variant="ghost" onClick={() => settle(c, "keep")} disabled={busy} busy={doing("keep")} busyLabel="Keeping…">
                    Keep mine
                  </Button>
                  <Button variant="primary" onClick={() => settle(c, "drop")} disabled={busy} busy={doing("drop")} busyLabel="Taking…">
                    Use theirs
                  </Button>
                </>
              ) : (
                <>
                  <Button variant="ghost" onClick={() => settle(c, "theirs")} disabled={busy} busy={doing("theirs")} busyLabel="Taking…">
                    Use theirs
                  </Button>
                  {team?.role !== "reader" && (
                    <Button variant="primary" onClick={() => settle(c, "mine")} disabled={busy} busy={doing("mine")} busyLabel="Sharing…">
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
              <Button variant="primary" onClick={share} busy={sharing} busyLabel="Sharing…">
                Share with the team
              </Button>
            )}
          </div>
        )}
        {shareError && <p className="p-secondary" style={{ color: "var(--danger)" }}>{shareError}</p>}

        {locked ? null : (
        <div className="tabs" role="tablist">
          {(
            [
              ["secrets", "Secrets", v.secrets],
              ["files", "Files", files.length],
              ["machines", "Machines", access.length ? machines.filter((m) => access.includes(m.id)).length : there],
              ["people", "People", env !== DEV && ev?.restricted && ev.readers ? ev.readers.length : (projectTeam?.members.length ?? 0) + 1],
              ["history", "History", null],
            ] as const
          ).map(([id, label, n]) => (
            <button key={id} role="tab" aria-selected={tab === id} className={tab === id ? "tab tab-on" : "tab"} onClick={() => setTab(id)}>
              {label}
              {n !== null && <span className="p-label">{n}</span>}
            </button>
          ))}
        </div>
        )}

        <div className="project-body">
          <div className="project-main">
            {locked && ev && <LockedEnv project={p} env={ev} />}
            {!locked && tab === "secrets" &&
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
                                aria-busy={keeping === k.key || undefined}
                                onClick={() => toggleKeep(k, !here)}
                                title={
                                  here
                                    ? `Take the shared value for ${k.key} on ${status.machine}`
                                    : `Keep ${status.machine}'s current value for ${k.key}: other machines' changes leave it alone, and edits to it here stay here`
                                }
                              >
                                <Busy on={keeping === k.key} label={here ? "Taking the shared value" : "Keeping this machine's value"}>
                                  {here ? "Use shared" : "Keep own"}
                                </Busy>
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

            {!locked && tab === "files" && (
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
            {!locked && tab === "files" && p.envs && <Mirrors project={p} files={files.map((f) => f.path)} refresh={refresh} />}

            {!locked && tab === "machines" && (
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
                    disabled={!pol?.admin || ruleBusy !== null}
                    busy={ruleBusy === "all" || ruleBusy === "chosen" ? ruleBusy : null}
                    title={!pol?.admin ? "This machine follows here, so it can't change who settles" : undefined}
                    onChange={(v) => setSettlers(v === "all" ? [] : [(sources.find((m) => m.self) ?? sources[0])?.id].filter((x): x is string => !!x), v)}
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
                            disabled={!pol?.admin || ruleBusy !== null || (on && settlers.length === 1)}
                            aria-busy={ruleBusy === m.id || undefined}
                            onClick={() => setSettlers(on ? settlers.filter((x) => x !== m.id) : [...settlers, m.id], m.id)}
                          >
                            <Busy on={ruleBusy === m.id}>{m.name}</Busy>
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
                  const c = v.sync[m.id] ?? { state: "none" as const };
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

            {!locked && tab === "people" && (env === DEV || !ev ? <People project={p} model={model} go={go} open={open} refresh={refresh} /> : <EnvPeople project={p} env={ev} model={model} go={go} open={open} refresh={refresh} />)}

            {!locked && tab === "history" && <ActivityList items={v.history ?? []} showProject={false} undone={refresh} />}
          </div>

          <aside className="project-side">
            <div>
              <div className="side-title">
                <span className="p-label">on this machine</span>
              </div>
              {allCheckouts.length === 0 ? (
                <p className="p-secondary">No checkout here.</p>
              ) : (
                allCheckouts.map((c) => {
                  const fs = c.files ?? [];
                  const worst = fs.find((f) => f.state === "conflict") ?? fs.find((f) => f.state !== "synced");
                  return (
                    <div key={c.root} className={hasEnvs ? "side-checkout" : undefined}>
                    <div className="side-row">
                      {c.root === allCheckouts[0].root ? <FolderGit2 size={13} color="var(--text-4)" /> : <GitBranch size={13} color="var(--text-4)" />}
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
                    {hasEnvs && <CheckoutEnv project={p} checkout={c} refresh={refresh} />}
                    </div>
                  );
                })
              )}
              {allCheckouts.some((c) => !c.sends && (c.files ?? []).some((f) => f.unsent)) && (
                <p className="p-secondary" style={{ marginTop: 8, whiteSpace: "normal" }}>
                  {status.role === "follower" ? "This machine is a follower: " : "Portal filled in this checkout, so "}
                  its edits stay here until you run <span className="p-mono">portal push</span> in it.
                </p>
              )}
              {allCheckouts.some((c) => c.warnings?.length) && (
                <p className="p-label" style={{ color: "var(--warn)", marginTop: 8, whiteSpace: "normal" }}>
                  {allCheckouts.flatMap((c) => c.warnings ?? [])[0]}
                </p>
              )}
            </div>

            <div>
              <SectionHeader index="▸" tone="agent" title="Run an agent with these secrets" />
              <div className="agent-panel">
                <Mosaic width={320} height={64} cell={16} palette="agent" seed={p.name.length * 7 + 3} />
                <div className="agent-command">
                  <CommandBox command={env === DEV || locked || allCheckouts.some((c) => envOf(c) === env) ? "portal run -- claude" : `portal run --env ${env} -- claude`} />
                </div>
              </div>
              <p className="p-secondary" style={{ whiteSpace: "normal", marginTop: 10 }}>
                Injected into that one process. Nothing touches disk, so it works on machines that only run agents.
              </p>
            </div>
            <p className="p-label" style={{ whiteSpace: "normal" }}>
              {hasEnvs && `${env} · `}
              {locked ? "locked" : `${plural(files.length, "file")} · ${plural(v.secrets, "secret")}`} · end-to-end encrypted
            </p>
            {env !== DEV && envs?.adds && <RemoveEnv project={p} env={env} done={() => setEnvName(DEV)} refresh={refresh} />}
            {env === DEV && (!projectTeam || projectTeam.mine) && (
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

/** Who the project is shared with: by name (T1), and through the teams it's
 * given to (SYNC-RULES §4.11). */
function People({
  project: p,
  model,
  go,
  open,
  refresh,
}: {
  project: Project;
  model: Model;
  go: (r: Route) => void;
  open: (o: Overlay) => void;
  refresh: () => Promise<void>;
}) {
  const team = p.team;
  const members = team?.members ?? [];
  const mine = !team || team.mine;
  const manages = !team || team.manages;
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const [removed, setRemoved] = useState<{ name: string; readable: string[]; out: boolean } | null>(null);
  // The role someone is being changed to, or an answer to a request.
  const [to, setTo] = useState<string | null>(null);
  // A role by name that would lift a team's limit on environments asks first.
  const [raising, setRaising] = useState<{ account: string; role: Member["role"] } | null>(null);
  const teams = team?.teams ?? [];
  const through = new Map((team?.through ?? []).map((t) => [t.account, t]));
  const keptOut = (team?.through ?? []).filter((t) => t.out);
  // The row stays busy until the change shows; then() runs after that.
  const run = async (key: string, fn: () => Promise<unknown>, then?: () => void) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      await refresh();
      then?.();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setBusy(null);
      setTo(null);
    }
  };
  const change = (m: Member, c: { role?: Member["role"]; remove?: boolean }) => {
    const out = (through.get(m.account)?.teams.length ?? 0) > 0;
    let readable: string[] = [];
    setTo(c.role ?? null);
    return run(
      m.account,
      async () => {
        readable = (await api.setMember(p.vault_id, m.account, c)).readable ?? [];
      },
      () => {
        if (c.remove) setRemoved({ name: m.name, readable, out });
        setRemoving(null);
        setRaising(null);
      },
    );
  };
  const answer = (account: string, a: "decline" | "reader" | "writer") => {
    setTo(a);
    run(account, () => api.answer(p.vault_id, account, a === "decline" ? { decline: true } : { role: a }));
  };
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
          const via = through.get(m.account);
          const viaNames = andList((via?.teams ?? []).map((t) => t.name));
          // Their teams' role is the least they have here.
          const writes = !!via?.teams.some((t) => teams.find((g) => g.id === t.id)?.role === "writer");
          const choices = roles.filter((r) => !(writes && r.value === "reader"));
          const limited = !m.service && !!m.envs?.length;
          return (
            <div key={m.account} className="row row-person">
              <span className="person-mark">{m.name.slice(0, 1).toUpperCase()}</span>
              <span className="person-who">
                <span className="person-name">
                  <span style={{ fontWeight: 500 }}>{m.name}</span>
                  {m.account === team?.me && <span className="p-secondary">you</span>}
                  <span className="p-label">{m.account.slice(0, 8)}</span>
                </span>
                {via && viaNames && (
                  <span className="p-secondary">
                    through {viaNames}
                    {via.direct ? ", and by name" : ""}
                    {limited ? ` · ${andList(m.envs!)} only` : ""}
                  </span>
                )}
              </span>
              {canChange && raising?.account === m.account ? (
                <span className="person-confirm">
                  <span className="p-secondary">By name, they read every open environment.</span>
                  <Button variant="ghost" onClick={() => setRaising(null)} disabled={busy === m.account}>
                    Cancel
                  </Button>
                  <Button variant="primary" onClick={() => change(m, { role: raising.role })} busy={busy === m.account} busyLabel="Changing…">
                    Make {raising.role}
                  </Button>
                </span>
              ) : canChange && removing === m.account ? (
                <span className="person-confirm">
                  <span className="p-secondary">
                    {viaNames ? `Out of this project only, and kept out. New key.` : `New key; ${m.service ? "it keeps what it" : "they keep what they"} read.`}
                  </span>
                  <Button variant="ghost" onClick={() => setRemoving(null)} disabled={busy === m.account}>
                    Cancel
                  </Button>
                  <Button variant="danger" onClick={() => change(m, { remove: true })} busy={busy === m.account} busyLabel="Removing…">
                    Remove {m.name}
                  </Button>
                </span>
              ) : (
                <span className="person-controls">
                  {canChange && !m.service && choices.length > 1 ? (
                    <Segmented
                      label={`${m.name}'s role`}
                      title={writes ? `A writer through ${viaNames}: to make them a reader, give the team less` : undefined}
                      value={m.role}
                      options={choices}
                      disabled={busy !== null}
                      busy={busy === m.account ? (to as Member["role"] | null) : null}
                      onChange={(role) => role !== m.role && (limited ? setRaising({ account: m.account, role }) : change(m, { role }))}
                    />
                  ) : (
                    <span className={m.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{m.service ? "service" : m.role}</span>
                  )}
                  {canChange && (
                    <button className="link danger-link" onClick={() => setRemoving(m.account)}>
                      Remove…
                    </button>
                  )}
                </span>
              )}
            </div>
          );
        })}
        {keptOut.map((t) => (
          <div key={t.account} className="row">
            <span className="person-mark person-mark-off">{t.name.slice(0, 1).toUpperCase()}</span>
            <span style={{ fontWeight: 500, color: "var(--text-3)" }}>{t.name}</span>
            <span className="p-secondary team-clip">kept out, though {andList(t.teams.map((x) => x.name))} {t.teams.length === 1 ? "has" : "have"} it</span>
            <span style={{ flex: 1 }} />
            {manages && (
              <Button variant="ghost" busy={busy === t.account} busyLabel="Letting in…" onClick={() => run(t.account, () => api.team({ action: "let-in", vault_id: p.vault_id, member: t.account }).then(() => setRemoved(null)))}>
                Let back in
              </Button>
            )}
          </div>
        ))}
      </div>
      {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
      {removed && (
        <p className="p-secondary people-note" style={{ color: "var(--warn)" }}>
          {removed.name} is out, and the project has a new key.{removed.out ? " They stay out until you let them back in." : ""}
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
                <Button variant="ghost" onClick={() => answer(r.account, "decline")} disabled={busy !== null} busy={busy === r.account && to === "decline"} busyLabel="Declining…">
                  Not now
                </Button>
                <Button variant="ghost" onClick={() => answer(r.account, "reader")} disabled={busy !== null} busy={busy === r.account && to === "reader"} busyLabel="Letting in…">
                  Let in as reader
                </Button>
                <Button variant="primary" onClick={() => answer(r.account, "writer")} disabled={busy !== null} busy={busy === r.account && to === "writer"} busyLabel="Letting in…">
                  Let in as writer
                </Button>
              </div>
            ))}
          </div>
        </div>
      )}
      <ProjectTeams project={p} model={model} go={go} open={open} />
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

/** The teams a project is given to (SYNC-RULES §4.11). */
function ProjectTeams({ project: p, model, go, open }: { project: Project; model: Model; go: (r: Route) => void; open: (o: Overlay) => void }) {
  const teams = p.team?.teams ?? [];
  const manages = !p.team || p.team.manages;
  if (teams.length === 0 && !manages) return null;
  return (
    <div className="people-section people-teams">
      <SectionHeader
        index="+"
        tone="brand"
        title="Teams"
        right={
          manages && teams.length > 0 ? (
            <span className="head-action">
              <Button variant="ghost" onClick={() => open({ kind: "team-give", vault: p.vault_id })}>
                Give a team access
              </Button>
            </span>
          ) : undefined
        }
      />
      {teams.length === 0 ? (
        <div className="empty agents-empty">
          <span className="p-secondary team-wrap">No team has this project. Give it to one, and everyone in the team gets it, limited to the environments you choose.</span>
          <Button variant="ghost" onClick={() => open((model.teams ?? []).some((t) => t.runs && !t.deleted) ? { kind: "team-give", vault: p.vault_id } : { kind: "new-team", vault: p.vault_id })}>
            Give a team access
          </Button>
        </div>
      ) : (
        <div className="rows">
          {teams.map((g) => {
            const mineToo = model.teams?.find((t) => t.id === g.id);
            return (
              <div key={g.id} className="team-reach">
                <div className="team-reach-line">
                  {mineToo ? (
                    <button className="link team-reach-name" onClick={() => go({ view: "team", id: g.id })}>
                      {g.name}
                    </button>
                  ) : (
                    <span className="team-reach-name">{g.name}</span>
                  )}
                  <span className={g.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{g.role === "reader" ? "readers" : "writers"}</span>
                  <Reads project={p} reads={g.reads} all={g.all} />
                  <span className="team-reach-links">
                    {manages && mineToo?.runs && (
                      <button className="link team-link" onClick={() => open({ kind: "team-give", team: g.id, vault: p.vault_id })}>
                        Change…
                      </button>
                    )}
                    {manages && (
                      <button className="link danger-link" onClick={() => open({ kind: "team-take", team: g.id, name: g.name, vault: p.vault_id })}>
                        Take off…
                      </button>
                    )}
                  </span>
                </div>
              </div>
            );
          })}
        </div>
      )}
      <OlderNote older={p.team?.older} />
    </div>
  );
}

function Invite({ project: p, invite, refresh }: { project: Project; invite?: TeamInvite; refresh: () => Promise<void> }) {
  const [kind, setKind] = useState<"writer" | "reader" | "service">("writer");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [started, setStarted] = useState<TeamInvite | null>(null);
  // A service machine can be invited to chosen environments (SYNC-RULES §4.10).
  const envNames = (p.envs?.list ?? []).filter((e) => e.name !== DEV && !e.locked).map((e) => e.name);
  const [svcEnvs, setSvcEnvs] = useState<string[]>([]);
  // The model follows the invite; until the next sync, the reply has it.
  const inv = invite ?? started ?? undefined;
  const start = async () => {
    setBusy(true);
    setError(null);
    try {
      const made = await api.invite(p.vault_id, kind === "service" ? "reader" : kind, kind === "service", kind === "service" ? svcEnvs : undefined);
      await refresh();
      setStarted(made);
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setBusy(false);
    }
  };
  const cancel = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.cancelInvite(p.vault_id);
      await refresh();
      setStarted(null);
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  };
  const command = inv ? `portal team accept ${inv.code} --relay ${inv.relay}${inv.service ? " --yes" : ""}` : "";
  return (
    <div className="people-invite">
      <SectionHeader index="+" tone="brand" title="Invite someone to this project only" />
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
            <Waiting />
            <span className="p-secondary">
              Waiting for {inv.service ? "the machine" : "them"} as a {inv.service ? "team-owned reader" : inv.role}. The code works once, until{" "}
              {new Date(inv.expires).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}.
            </span>
            <span style={{ flex: 1 }} />
            <Button variant="ghost" onClick={cancel} busy={busy}>
              Cancel
            </Button>
          </div>
          {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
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
            <Button variant="primary" onClick={start} busy={busy} busyLabel="Creating…">
              Create invite code
            </Button>
          </div>
          {kind === "service" && envNames.length > 0 && (
            <div className="invite-envs">
              <span className="p-label">reads</span>
              {envNames.map((n) => {
                const on = svcEnvs.includes(n);
                return (
                  <button
                    key={n}
                    className={on ? "kept-chip kept-chip-here chip-button" : "kept-chip chip-button"}
                    aria-pressed={on}
                    onClick={() => setSvcEnvs(on ? svcEnvs.filter((x) => x !== n) : [...svcEnvs, n])}
                  >
                    {n}
                  </button>
                );
              })}
              <span className="p-secondary">
                {svcEnvs.length === 0
                  ? "every open environment, following the branch"
                  : svcEnvs.length === 1
                    ? `${svcEnvs[0]} on any branch, and development`
                    : "these, following the branch, and development"}
              </span>
            </div>
          )}
          {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
        </>
      )}
    </div>
  );
}

/** An environment's name, in the warning colour for production. */
export function EnvTag({ name, restricted, dim }: { name: string; restricted?: boolean; dim?: boolean }) {
  const warn = envTone(name, restricted) === "warn";
  return (
    <span className={`env-tag${warn ? " env-tag-warn" : ""}${dim ? " env-tag-dim" : ""}`}>
      {name}
      {restricted && <Lock size={9} strokeWidth={2.4} />}
    </span>
  );
}

const errText = (e: unknown) => String(e instanceof Error ? e.message : e);

/** The environment switcher, the branch rules, and adding an environment
 * (SYNC-RULES §4.10). */
function Environments({ project: p, current, choose, refresh }: { project: Project; current: string; choose: (name: string) => void; refresh: () => Promise<void> }) {
  const envs = p.envs!;
  const checkouts = p.checkouts ?? [];
  const [adding, setAdding] = useState(false);
  const [mapping, setMapping] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const run = async (key: string, fn: () => Promise<unknown>) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      await refresh();
      return true;
    } catch (e) {
      setError(errText(e));
      return false;
    } finally {
      setBusy(null);
    }
  };
  const hasEnvs = envs.list.length > 1;
  return (
    <div className="envs">
      <div className="envbar" role="tablist" aria-label="Environment">
        <span className="p-label envbar-label">environment</span>
        {envs.list.map((e) => {
          const here = checkouts.filter((c) => envOf(c) === e.name).length;
          const warn = envTone(e.name, e.restricted) === "warn";
          return (
            <button
              key={e.name}
              role="tab"
              aria-selected={e.name === current}
              className={`envchip${e.name === current ? " envchip-on" : ""}${warn ? " envchip-warn" : ""}${e.locked ? " envchip-locked" : ""}`}
              onClick={() => choose(e.name)}
              title={e.locked ? `${e.name}: ${e.locked}` : here ? `${plural(here, "checkout")} here ${here === 1 ? "has" : "have"} ${e.name} values` : undefined}
            >
              {e.name}
              {(e.restricted || e.locked) && <Lock size={10} strokeWidth={2.2} />}
              {here > 0 && <span className="envchip-here" aria-label={`${here} here`} />}
            </button>
          );
        })}
        <span style={{ flex: 1 }} />
        {envs.adds && !adding && (
          <button className="link" onClick={() => setAdding(true)}>
            + Add environment
          </button>
        )}
      </div>

      {hasEnvs && (
        <div className="branchrules">
          <span className="p-label envbar-label">branches</span>
          <span className="branchrules-list">
            {envs.branches.map((r) => (
              <span key={r.pattern} className="branchrule">
                <GitBranch size={11} color="var(--text-4)" />
                <span className="p-mono">{r.pattern}</span>
                <span className="branchrule-arrow">→</span>
                <EnvTag name={r.env} restricted={envs.list.find((e) => e.name === r.env)?.restricted} />
                {envs.runs && (
                  <button
                    className="branchrule-x"
                    aria-label={`Remove the rule for ${r.pattern}`}
                    title={`Checkouts on ${r.pattern} get development`}
                    disabled={busy !== null}
                    aria-busy={busy === `unmap:${r.pattern}` || undefined}
                    onClick={() => run(`unmap:${r.pattern}`, () => api.envs({ vault_id: p.vault_id, action: "unmap", pattern: r.pattern }))}
                  >
                    <Busy on={busy === `unmap:${r.pattern}`}>×</Busy>
                  </button>
                )}
              </span>
            ))}
            <span className="branchrule branchrule-rest">
              <span className="p-secondary">{envs.branches.length ? "anything else" : "every branch"}</span>
              <span className="branchrule-arrow">→</span>
              <EnvTag name={DEV} />
            </span>
          </span>
          {envs.runs && !mapping && (
            <button className="link" onClick={() => setMapping(true)}>
              + Map a branch
            </button>
          )}
        </div>
      )}

      {hasEnvs && (envs.older?.length ?? 0) > 0 && (
        <div className="banner banner-warn banner-share">
          <Chip tone="warn">older portal</Chip>
          <span className="p-secondary" style={{ whiteSpace: "normal" }}>
            <span style={{ color: "var(--text)" }}>{andList(envs.older!)}</span> {envs.older!.length === 1 ? "runs" : "run"} Portal from before environments. If{" "}
            {envs.older!.length === 1 ? "it revokes" : "one of them revokes"} a machine or removes someone, only development moves to a new key until a newer
            machine syncs. Update {envs.older!.length === 1 ? "it" : "them"}: <span className="p-mono">portal update</span>.
          </span>
        </div>
      )}
      {mapping && <MapBranch project={p} current={current} busy={busy !== null} run={run} close={() => setMapping(false)} />}
      {adding && (
        <AddEnv
          project={p}
          busy={busy !== null}
          run={run}
          close={(made) => {
            setAdding(false);
            if (made) choose(made);
          }}
        />
      )}
      {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
    </div>
  );
}

type Run = (key: string, fn: () => Promise<unknown>) => Promise<boolean>;

const mirrorNote: Record<MirrorStatus["state"], { tone: Tone; text: string }> = {
  written: { tone: "ok", text: "written" },
  pending: { tone: "empty", text: "the next sync writes it" },
  edited: { tone: "warn", text: "edited here: Portal stopped writing it" },
  exists: { tone: "warn", text: "already here, not from Portal" },
  tracked: { tone: "warn", text: "not in .gitignore: not written" },
  "no-source": { tone: "empty", text: "no source file here" },
  inject: { tone: "empty", text: "inject-only: not written" },
};

/** Files every checkout also writes at other paths: one environment into several files. */
function Mirrors({ project: p, files, refresh }: { project: Project; files: string[]; refresh: () => Promise<void> }) {
  const envs = p.envs!;
  const here = (p.checkouts ?? []).flatMap((c) => c.mirrors ?? []);
  const [adding, setAdding] = useState(false);
  const [from, setFrom] = useState(files.find((f) => f === ".env") ?? files[0] ?? "");
  const [to, setTo] = useState("");
  const [keys, setKeys] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const run = async (key: string, fn: () => Promise<unknown>) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      await refresh();
      return true;
    } catch (e) {
      setError(errText(e));
      return false;
    } finally {
      setBusy(null);
    }
  };
  if (envs.mirrors.length === 0 && !envs.runs) return null;
  const isEnv = /(^|\/)\.env(\.|$)/.test(from);
  const submit = async () => {
    const ks = isEnv ? keys.split(/[\s,]+/).filter(Boolean) : [];
    if (await run("add", () => api.envs({ vault_id: p.vault_id, action: "mirror", from, to: to.trim(), keys: ks.length ? ks : undefined }))) {
      setAdding(false);
      setTo("");
      setKeys("");
    }
  };
  return (
    <div className="mirrors">
      <div className="mirrors-head">
        <span className="p-label">mirrors</span>
        <span className="p-secondary">written again at another path in every checkout, with its values. Edit the source, not the mirror.</span>
        <span style={{ flex: 1 }} />
        {envs.runs && !adding && (
          <button className="link" onClick={() => setAdding(true)}>
            + Mirror a file
          </button>
        )}
      </div>
      {envs.mirrors.map((m) => {
        const st = here.find((x) => x.to === m.to);
        const note = st ? mirrorNote[st.state] : null;
        return (
          <div key={m.to} className="table-row mirror-row">
            <span className="p-mono" style={{ color: "var(--text)" }}>
              {m.to}
            </span>
            <span className="p-secondary">
              {m.keys?.length ? <span className="p-mono">{m.keys.join(", ")}</span> : "all"} of <span className="p-mono">{m.from}</span>
            </span>
            <span className="state">
              {note ? (
                <>
                  <StatusSquare tone={note.tone} />
                  <span className="p-label" style={note.tone === "warn" ? { color: "var(--warn)" } : undefined}>
                    {note.text}
                  </span>
                </>
              ) : (
                <span className="p-label">no checkout</span>
              )}
            </span>
            <span style={{ textAlign: "right" }}>
              {envs.runs && (
                <button
                  className="link danger-link"
                  disabled={busy !== null}
                  aria-busy={busy === `rm:${m.to}` || undefined}
                  title="Checkouts delete it, unless it was edited there"
                  onClick={() => run(`rm:${m.to}`, () => api.envs({ vault_id: p.vault_id, action: "unmirror", to: m.to }))}
                >
                  <Busy on={busy === `rm:${m.to}`} label="Removing…">
                    Stop
                  </Busy>
                </button>
              )}
            </span>
          </div>
        );
      })}
      {adding && (
        <div className="envform mirror-form">
          <div className="envform-row">
            <span className="p-label envform-label">file</span>
            <select className="input p-mono envform-input" value={from} onChange={(e) => setFrom(e.target.value)} aria-label="File to mirror">
              {files.map((f) => (
                <option key={f} value={f}>
                  {f}
                </option>
              ))}
            </select>
          </div>
          <div className="envform-row">
            <span className="p-label envform-label">also at</span>
            <input
              className="input p-mono envform-input"
              value={to}
              autoFocus
              aria-label="Path of the mirror"
              placeholder=".env.local"
              spellCheck={false}
              onChange={(e) => setTo(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && to.trim() && submit()}
            />
          </div>
          {isEnv && (
            <div className="envform-row">
              <span className="p-label envform-label">only keys</span>
              <input
                className="input p-mono envform-input"
                value={keys}
                aria-label="Only these keys"
                placeholder="all, or NEXT_PUBLIC_*"
                spellCheck={false}
                onChange={(e) => setKeys(e.target.value)}
                onKeyDown={(e) => e.key === "Enter" && to.trim() && submit()}
              />
            </div>
          )}
          <p className="p-secondary envform-note">Portal writes it only where git ignores the path, and never over an edit made to it.</p>
          <div className="envform-row" style={{ marginLeft: 80 }}>
            <Button variant="primary" onClick={submit} disabled={busy !== null || !to.trim() || !from} busy={busy === "add"} busyLabel="Adding…">
              Mirror
            </Button>
            <Button variant="ghost" onClick={() => setAdding(false)} disabled={busy !== null}>
              Cancel
            </Button>
          </div>
        </div>
      )}
      {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
    </div>
  );
}

/** "a", "a and b", "a, b and c". */
export const andList = (xs: string[]) => (xs.length < 2 ? xs.join("") : `${xs.slice(0, -1).join(", ")} and ${xs[xs.length - 1]}`);

function MapBranch({ project: p, current, busy, run, close }: { project: Project; current: string; busy: boolean; run: Run; close: () => void }) {
  const envs = p.envs!;
  const names = envs.list.map((e) => e.name);
  const [pattern, setPattern] = useState("");
  const [env, setEnv] = useState(current !== DEV ? current : (names.find((n) => n !== DEV) ?? DEV));
  const submit = async () => {
    if (await run("map", () => api.envs({ vault_id: p.vault_id, action: "map", pattern: pattern.trim(), env }))) close();
  };
  return (
    <div className="envform">
      <div className="envform-row">
        <span className="p-label envform-label">branch</span>
        <input
          className="input p-mono envform-input"
          autoFocus
          value={pattern}
          onChange={(e) => setPattern(e.target.value)}
          onKeyDown={(e) => e.key === "Enter" && pattern.trim() && !busy && submit()}
          placeholder="main, or release/*"
          spellCheck={false}
        />
        <span className="branchrule-arrow">→</span>
        <Segmented label="Environment" value={env} options={names.map((n) => ({ value: n, label: n }))} onChange={setEnv} />
      </div>
      <p className="p-secondary envform-note">
        The first rule that matches wins; a new one goes first. Checkouts here switch within a few seconds, unless they have edits not sent yet.
      </p>
      <div className="envform-foot">
        <Button variant="ghost" onClick={close} disabled={busy}>
          Cancel
        </Button>
        <Button variant="primary" onClick={submit} disabled={!pattern.trim()} busy={busy} busyLabel="Mapping…">
          Map
        </Button>
      </div>
    </div>
  );
}

function AddEnv({ project: p, busy, run, close }: { project: Project; busy: boolean; run: Run; close: (made?: string) => void }) {
  const envs = p.envs!;
  const shared = !!p.team && (p.team.members.length > 0 || !p.team.mine);
  const [name, setName] = useState(envs.list.some((e) => e.name === "production") ? "" : "production");
  const [from, setFrom] = useState<string>(DEV);
  const [restricted, setRestricted] = useState(false);
  const n = name.trim();
  const branch = envs.default_branch;
  // As in `portal env add production`: offer the default branch, if no rule has it.
  const offerMap = !!branch && n === "production" && !envs.branches.some((r) => r.pattern === branch);
  const [map, setMap] = useState(true);
  const valid = /^[a-z][a-z0-9-]*$/.test(n) && !envs.list.some((e) => e.name === n);
  const readable = envs.list.filter((e) => !e.locked).map((e) => e.name);
  const submit = async () => {
    const ok = await run("add", () =>
      api.envs({
        vault_id: p.vault_id,
        action: "add",
        env: n,
        ...(from === "" ? { empty: true } : { from }),
        restricted,
        ...(offerMap && map ? { map: branch } : {}),
      }),
    );
    if (ok) close(n);
  };
  return (
    <div className="envform">
      <div className="envform-row">
        <span className="p-label envform-label">name</span>
        <input
          className="input p-mono envform-input"
          autoFocus
          value={name}
          onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => e.key === "Enter" && valid && !busy && submit()}
          placeholder="staging"
          spellCheck={false}
        />
      </div>
      <div className="envform-row">
        <span className="p-label envform-label">starts as</span>
        <Segmented
          label="Starts as"
          value={from}
          options={[...readable.map((e) => ({ value: e, label: `copy of ${e}` })), { value: "", label: "empty" }]}
          onChange={setFrom}
        />
      </div>
      <p className="p-secondary envform-note">
        {from === ""
          ? "No files: add them from a checkout on it."
          : `The same files and values as ${from}, to change from there. Until each key is changed, Portal shows which still have ${from}'s values.`}
      </p>
      <div className="envform-check">
        <Checkbox checked={restricted} onChange={setRestricted} label="Restricted" />
        <span>
          <span style={{ color: "var(--text)" }}>Restricted.</span>{" "}
          <span className="p-secondary">
            {shared ? "Read by you, the admins and the people you grant. " : "Read by you, and the people you grant once the project is shared. "}
            Of your machines, this one only; give it to others from its Machines tab.
          </span>
        </span>
      </div>
      {offerMap && (
        <div className="envform-check">
          <Checkbox checked={map} onChange={setMap} label={`Map ${branch}`} />
          <span>
            Give checkouts on <span className="p-mono">{branch}</span> production values.
          </span>
        </div>
      )}
      <div className="envform-foot">
        <span className="p-secondary" style={{ flex: 1 }}>
          {n && !valid && (envs.list.some((e) => e.name === n) ? `${n} already exists.` : "Lowercase letters, digits and dashes, starting with a letter.")}
        </span>
        <Button variant="ghost" onClick={() => close()} disabled={busy}>
          Cancel
        </Button>
        <Button variant="primary" onClick={submit} disabled={!valid} busy={busy} busyLabel="Making…">
          Make {n || "environment"}
        </Button>
      </div>
    </div>
  );
}

/** A checkout's branch and environment, and choosing to pin it. */
function CheckoutEnv({ project: p, checkout: c, refresh }: { project: Project; checkout: Checkout; refresh: () => Promise<void> }) {
  const envs = p.envs!;
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState<string | null>(null); // the environment asked for; "" follows the branch
  const [error, setError] = useState<string | null>(null);
  const env = envOf(c);
  const restricted = envs.list.find((e) => e.name === env)?.restricted;
  const use = async (to: string) => {
    setBusy(to);
    setError(null);
    try {
      await api.envs({ vault_id: p.vault_id, action: "use", root: c.root, env: to });
      await refresh();
      setOpen(false);
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(null);
    }
  };
  const held = c.env_held && !c.env_held.startsWith("switching");
  return (
    <div className="side-env">
      <div className="side-env-line">
        <span className="p-label side-env-why">{c.env_pinned ? (c.branch ? `${c.branch} · pinned` : "pinned") : c.branch || c.env_why || "no branch"}</span>
        <span className="branchrule-arrow">→</span>
        <EnvTag name={env} restricted={restricted} />
        {c.env_held?.startsWith("switching") && (
          <span className="side-env-switching" role="status">
            <Pixels />
            <span className="p-label">switching…</span>
          </span>
        )}
        <span style={{ flex: 1 }} />
        <button className="link side-env-change" onClick={() => setOpen(!open)} aria-expanded={open}>
          {open ? "Done" : "Change"}
        </button>
      </div>
      {c.env_wanted && (
        <p className="p-label side-env-note">
          {c.branch} → {c.env_wanted}, which isn't on this machine: {env} values here.
        </p>
      )}
      {held && <p className="p-label side-env-note side-env-held">{c.env_held}</p>}
      {c.error && <p className="p-label side-env-note side-env-held">{c.error}</p>}
      {open && (
        <div className="side-env-pick">
          <button className={!c.env_pinned ? "kept-chip kept-chip-here chip-button" : "kept-chip chip-button"} disabled={busy !== null} onClick={() => use("")} aria-pressed={!c.env_pinned}>
            <Busy on={busy === ""}>follow branch</Busy>
          </button>
          {envs.list
            .filter((e) => !e.locked)
            .map((e) => {
              const on = !!c.env_pinned && env === e.name;
              return (
                <button key={e.name} className={on ? "kept-chip kept-chip-here chip-button" : "kept-chip chip-button"} disabled={busy !== null} onClick={() => use(e.name)} aria-pressed={on}>
                  <Busy on={busy === e.name}>{e.name}</Busy>
                </button>
              );
            })}
        </div>
      )}
      {open && <p className="p-secondary side-env-explain">Pinned, it keeps those values on any branch. Edits not sent yet hold a switch back.</p>}
      {error && <p className="p-label side-env-note side-env-held">{error}</p>}
    </div>
  );
}

/** In place of an environment this machine can't read. */
function LockedEnv({ project: p, env: e }: { project: Project; env: EnvView }) {
  const owner = p.team && !p.team.mine ? p.team.owner_name || "the owner" : "you";
  const letIn = e.locked === "not let in";
  return (
    <div className="env-locked">
      <Lock size={18} strokeWidth={1.6} color="var(--text-4)" />
      <div className="env-locked-text">
        <span style={{ fontWeight: 500 }}>{letIn ? (e.restricted ? `${e.name} is restricted, and you're not in it.` : `You're not in ${e.name}: your team's access doesn't include it.`) : `${e.name} isn't on this machine.`}</span>
        <span className="p-secondary">
          {letIn
            ? `${e.restricted ? `Its values stay with ${owner === "you" ? "the owner" : owner}, the admins and those they grant.` : "This machine never gets its key."} Checkouts here on a branch mapped to ${e.name} get development values.`
            : `${e.restricted ? "A restricted environment starts on the machine that made it. " : ""}Give this machine access from one that reads ${e.name}: open its Machines tab there, or run this on it. Until then, checkouts here get development values.`}
        </span>
        {!letIn && <CommandBox command={`portal access add <this machine> --env ${e.name}`} />}
      </div>
    </div>
  );
}

/** Who reads an environment: everyone in the project, or for a restricted
 * one the owner, the admins and those granted (SYNC-RULES §4.10). */
function EnvPeople({
  project: p,
  env: e,
  model,
  go,
  open,
  refresh,
}: {
  project: Project;
  env: EnvView;
  model: Model;
  go: (r: Route) => void;
  open: (o: Overlay) => void;
  refresh: () => Promise<void>;
}) {
  const envs = p.envs!;
  const team = p.team;
  const members = team?.members ?? [];
  const shared = !!team && (members.length > 0 || !team.mine);
  const runs = envs.runs;
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<string | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const run = async (key: string, fn: () => Promise<unknown>) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      await refresh();
      setConfirm(null);
    } catch (err) {
      setError(errText(err));
    } finally {
      setBusy(null);
    }
  };
  const setRestricted = (on: boolean) =>
    run("restrict", async () => {
      await api.envs({ vault_id: p.vault_id, action: on ? "restrict" : "open", env: e.name });
      setNote(on ? `${e.name} is restricted, with a new key: the admins read it, and those you grant.` : `Everyone in the project reads ${e.name} now.`);
    });
  const readers = e.readers ?? [];
  const reads = new Set(readers.map((r) => r.account));
  const outside = members.filter((m) => !reads.has(m.account) && m.role !== "admin");
  const ownerName = team?.owner_name || (team?.mine ? "You" : "Owner");
  // The teams that reach this environment, per person they bring.
  const via = (account: string) => {
    const names = (team?.through?.find((t) => t.account === account && !t.out)?.teams ?? [])
      .filter((t) => team?.teams?.find((g) => g.id === t.id)?.reads.includes(e.name))
      .map((t) => t.name);
    return names.length ? <span className="p-secondary">through {andList(names)}</span> : null;
  };
  return (
    <>
      <div className="rules">
        <div className="rules-row">
          <span className="p-label">read by</span>
          <Segmented
            label={`Who reads ${e.name}`}
            value={e.restricted ? "restricted" : "open"}
            options={[
              { value: "open", label: "everyone in the project" },
              { value: "restricted", label: "admins and those granted" },
            ]}
            disabled={!runs || busy !== null}
            busy={busy === "restrict" && !confirm ? (e.restricted ? "open" : "restricted") : null}
            title={!runs ? "The owner and the admins choose who reads it" : undefined}
            onChange={(val) => (val === "restricted" && shared ? setConfirm("restrict") : setRestricted(val === "restricted"))}
          />
          <span className="p-secondary rules-note">
            {e.restricted ? "Each person granted reads it with a role no higher than in the project." : "With the role each has in the project."}
          </span>
        </div>
        {confirm === "restrict" && (
          <div className="rules-row">
            <span className="p-label" />
            <span className="person-confirm" style={{ gridColumn: "2 / 4" }}>
              <span className="p-secondary">Only you and the admins keep it, and it moves to a new key. Grant others after.</span>
              <Button variant="ghost" onClick={() => setConfirm(null)} disabled={busy !== null}>
                Cancel
              </Button>
              <Button variant="danger" onClick={() => setRestricted(true)} disabled={busy !== null} busy={busy === "restrict"} busyLabel="Restricting…">
                Restrict {e.name}
              </Button>
            </span>
          </div>
        )}
      </div>

      {!shared ? (
        <p className="p-secondary people-note">
          Only you read {e.name} so far. Invite people to the project from development's People tab
          {e.restricted ? `; then choose here who of them reads ${e.name}.` : `: they read ${e.name} too.`}
        </p>
      ) : !e.restricted ? (
        <div className="rows">
          <div className="row">
            <span className="person-mark">{ownerName.slice(0, 1).toUpperCase()}</span>
            <span style={{ fontWeight: 500 }}>{ownerName}</span>
            {team?.mine && <span className="p-secondary">you</span>}
            <span style={{ flex: 1 }} />
            <span className="kept-chip kept-chip-here">owner</span>
          </div>
          {members
            .filter((m) => !m.envs?.length || m.envs.includes(e.name))
            .map((m) => (
              <div key={m.account} className="row">
                <span className="person-mark">{m.name.slice(0, 1).toUpperCase()}</span>
                <span style={{ fontWeight: 500 }}>{m.name}</span>
                {m.account === team?.me && <span className="p-secondary">you</span>}
                {via(m.account)}
                <span style={{ flex: 1 }} />
                <span className={m.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{m.service ? "service" : m.role}</span>
              </div>
            ))}
        </div>
      ) : (
        <>
          <div className="rows">
            {readers.map((r) => {
              const admin = r.role === "owner" || r.role === "admin";
              const svc = members.find((m) => m.account === r.account)?.service;
              const canRevoke = runs && !admin && !svc && r.account !== team?.me;
              return (
                <div key={r.account} className="row">
                  <span className="person-mark">{r.name.slice(0, 1).toUpperCase()}</span>
                  <span style={{ fontWeight: 500 }}>{r.name}</span>
                  {r.account === team?.me && <span className="p-secondary">you</span>}
                  {admin ? <span className="p-secondary">reads every environment</span> : via(r.account)}
                  <span style={{ flex: 1 }} />
                  {confirm === r.account ? (
                    <span className="person-confirm">
                      <span className="p-secondary">New key for {e.name}; they keep what they read.</span>
                      <Button variant="ghost" onClick={() => setConfirm(null)} disabled={busy !== null}>
                        Cancel
                      </Button>
                      <Button
                        variant="danger"
                        disabled={busy !== null}
                        busy={busy === r.account}
                        busyLabel="Taking out…"
                        onClick={() =>
                          run(r.account, async () => {
                            const res = await api.envs({ vault_id: p.vault_id, action: "revoke", env: e.name, member: r.account });
                            const keys = res.readable ?? [];
                            setNote(
                              `${r.name} is out of ${e.name}, and it has a new key.${keys.length ? ` They could read ${keys.join(", ")}: change ${keys.length === 1 ? "it where it's" : "them where they're"} issued.` : ""}`,
                            );
                          })
                        }
                      >
                        Take {r.name} out
                      </Button>
                    </span>
                  ) : (
                    <>
                      <span className={r.role === "owner" || r.role === "admin" ? "kept-chip kept-chip-here" : r.role === "reader" ? "kept-chip" : "kept-chip role-source"}>
                        {svc ? "service" : r.role}
                      </span>
                      {canRevoke && (
                        <button className="link danger-link" onClick={() => setConfirm(r.account)}>
                          Take out…
                        </button>
                      )}
                    </>
                  )}
                </div>
              );
            })}
          </div>
          {outside.length > 0 && (
            <div className="people-section">
              <SectionHeader index="+" tone="brand" title={`Not in ${e.name}`} hint={runs ? "grant with a role no higher than theirs in the project" : undefined} />
              <div className="rows">
                {outside.map((m) => (
                  <div key={m.account} className="row">
                    <span className="person-mark person-mark-off">{m.name.slice(0, 1).toUpperCase()}</span>
                    <span style={{ fontWeight: 500, color: "var(--text-3)" }}>{m.name}</span>
                    <span className="p-label">{m.service ? "service" : `${m.role} in the project`}</span>
                    <span style={{ flex: 1 }} />
                    {runs && !m.service && (
                      <>
                        <Button
                          variant="ghost"
                          disabled={busy !== null}
                          busy={busy === `${m.account}:reader`}
                          busyLabel="Granting…"
                          onClick={() => run(`${m.account}:reader`, () => api.envs({ vault_id: p.vault_id, action: "grant", env: e.name, member: m.account, role: "reader" }))}
                        >
                          Grant as reader
                        </Button>
                        {m.role === "writer" && (
                          <Button
                            variant="primary"
                            disabled={busy !== null}
                            busy={busy === `${m.account}:writer`}
                            busyLabel="Granting…"
                            onClick={() => run(`${m.account}:writer`, () => api.envs({ vault_id: p.vault_id, action: "grant", env: e.name, member: m.account, role: "writer" }))}
                          >
                            Grant as writer
                          </Button>
                        )}
                      </>
                    )}
                  </div>
                ))}
              </div>
              {outside.some((m) => m.service) && (
                <p className="p-secondary people-note">
                  A service machine reads the environments it was invited to: <span className="p-mono">portal team invite --service --env {e.name}</span>.
                </p>
              )}
            </div>
          )}
        </>
      )}
      {note && <p className="p-secondary people-note" style={{ color: "var(--warn)" }}>{note}</p>}
      {error && <p className="p-secondary" style={{ color: "var(--danger)" }}>{error}</p>}
      <ProjectTeams project={p} model={model} go={go} open={open} />
      {!runs && shared && (
        <p className="p-secondary people-note">{team?.owner_name || "The owner"} and the admins choose who reads {e.name}.</p>
      )}
    </>
  );
}

function RemoveEnv({ project: p, env, done, refresh }: { project: Project; env: string; done: () => void; refresh: () => Promise<void> }) {
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const remove = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.envs({ vault_id: p.vault_id, action: "remove", env });
      await refresh();
      done();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="danger-zone">
      {confirm ? (
        <span className="person-confirm">
          <Button variant="ghost" onClick={() => setConfirm(false)} disabled={busy}>
            Cancel
          </Button>
          <Button variant="danger" onClick={remove} busy={busy} busyLabel="Removing…">
            Remove {env}
          </Button>
        </span>
      ) : (
        <button className="link danger-link" onClick={() => setConfirm(true)}>
          Remove {env}…
        </button>
      )}
      <span className="p-secondary" style={{ whiteSpace: "normal" }}>
        Its branch rules go, and checkouts on it go back to development once nothing would be lost.
      </span>
      {error && <span className="p-secondary" style={{ color: "var(--danger)" }}>{error}</span>}
    </div>
  );
}
