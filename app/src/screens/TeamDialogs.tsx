// The dialogs of teams that span projects (SYNC-RULES §4.11): create one,
// invite to it, join one, give it a project, and take any of that back.
import { useEffect, useRef, useState } from "react";
import { Button, Chip, StatusSquare } from "@portal/ui";
import type { Route } from "../App";
import { DEV, type JoinOffer, type Model, type Project, type Status, type Team, type TeamChanged, api, plural, shortProject } from "../api";
import { Checkbox, CommandBox, ErrorLine, Esc, Modal, Segmented } from "./common";
import { EnvTag, andList } from "./Project";

export type TeamOverlay =
  /** vault: a project to give it next. */
  | { kind: "new-team"; vault?: string }
  | { kind: "join" }
  | { kind: "team-invite"; team: string }
  /** Which team, or which project, is already chosen. */
  | { kind: "team-give"; team?: string; vault?: string }
  | { kind: "team-take"; team: string; name: string; vault: string }
  | { kind: "team-remove"; team: string; account: string }
  | { kind: "team-delete"; team: string };

interface Props<K extends TeamOverlay["kind"]> {
  overlay: Extract<TeamOverlay, { kind: K }>;
  model: Model;
  status: Status;
  go: (r: Route) => void;
  open: (o: TeamOverlay) => void;
  close: () => void;
  refresh: () => void;
}

export function TeamDialogs(props: Props<TeamOverlay["kind"]>) {
  const { overlay: o, ...rest } = props;
  switch (o.kind) {
    case "new-team":
      return <NewTeam overlay={o} {...rest} />;
    case "join":
      return <Join overlay={o} {...rest} />;
    case "team-invite":
      return <InviteToTeam overlay={o} {...rest} />;
    case "team-give":
      return <Give overlay={o} {...rest} />;
    default:
      return <TakeBack overlay={o} {...rest} />;
  }
}

export const errText = (e: unknown) => {
  const text = String(e instanceof Error ? e.message : e);
  if (text.includes("429 rate_limited")) return "Too many codes made or tried in a short time. Wait a few minutes, then try again.";
  return text;
};

/** Resolves once the app shows what an action did: the daemon rebuilds its
 *  model after every change, and the app polls it. */
export function useShown(model: Model, refresh: () => void): () => Promise<void> {
  const latest = useRef(model.built);
  latest.current = model.built;
  return async () => {
    const was = latest.current;
    refresh();
    for (let i = 0; i < 60 && latest.current === was; i++) await new Promise((r) => setTimeout(r, 100));
  };
}

/** Whether this machine may say what a team gets of the project. */
export function runsProject(p: Project): boolean {
  return p.envs ? p.envs.runs : !p.team || p.team.manages;
}

/** The environments a team reads of a project, as tags. */
export function Reads({ project, reads, all }: { project?: Project; reads: string[]; all: boolean }) {
  const list = project?.envs?.list;
  return (
    <span className="team-envs">
      {reads.map((n) => (
        <EnvTag key={n} name={n} restricted={list?.find((e) => e.name === n)?.restricted} />
      ))}
      <span className="p-secondary">{all ? "and any open one added later" : "only"}</span>
    </span>
  );
}

// ---- create ----

function NewTeam({ overlay, model, go, open, close, refresh }: Props<"new-team">) {
  const [name, setName] = useState("");
  const [as, setAs] = useState(model.person ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const shown = useShown(model, refresh);
  const ok = name.trim() !== "" && as.trim() !== "";
  const create = async () => {
    setBusy(true);
    setError(null);
    try {
      const { team } = await api.team({ action: "create", name: name.trim(), as: as.trim() });
      await shown();
      if (overlay.vault) return open({ kind: "team-give", team, vault: overlay.vault });
      go({ view: "team", id: team });
      close();
    } catch (e) {
      setError(errText(e));
      setBusy(false);
    }
  };
  return (
    <Modal width={520} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">Create a team</h2>
          <p className="p-desc">Next you give it projects and invite people.</p>
        </div>
        <Esc onClick={close} />
      </div>
      <form
        className="modal-body"
        onSubmit={(e) => {
          e.preventDefault();
          if (ok && !busy) create();
        }}
      >
        <div className="team-field">
          <label className="p-label" htmlFor="team-name">team name</label>
          <input id="team-name" className="input" autoFocus autoComplete="off" spellCheck={false} maxLength={60} placeholder="Design" value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <div className="team-field">
          <label className="p-label" htmlFor="team-as">your name</label>
          <input id="team-as" className="input" autoComplete="off" spellCheck={false} maxLength={60} value={as} onChange={(e) => setAs(e.target.value)} />
          <span className="p-secondary">How the people you invite will see you.</span>
        </div>
        <ErrorLine error={error} />
        <button type="submit" hidden />
      </form>
      <div className="modal-foot">
        <span style={{ flex: 1 }} />
        <Button variant="ghost" onClick={close}>Cancel</Button>
        <Button onClick={create} disabled={!ok || busy}>{busy ? "Creating…" : "Create team"}</Button>
      </div>
    </Modal>
  );
}

// ---- invite ----

function InviteToTeam({ overlay, model, open, close, refresh }: Props<"team-invite">) {
  const t = model.teams?.find((x) => x.id === overlay.team);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [again, setAgain] = useState(false);
  const shown = useShown(model, refresh);
  if (!t) return null;
  const inv = again && t.invite?.state !== "waiting" ? undefined : t.invite;
  const start = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.invite(t.id, "reader");
      await shown();
      setAgain(false);
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  };
  const cancel = async () => {
    setBusy(true);
    await api.cancelInvite(t.id).catch(() => undefined);
    await shown();
    setBusy(false);
    close();
  };
  const reach = t.projects.filter((r) => r.role);
  return (
    <Modal width={580} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">{inv?.state === "joined" ? `${inv.member} is in ${t.name}` : `Invite someone to ${t.name}`}</h2>
          <p className="p-desc">
            {inv?.state === "joined" ? "They get what the team has, and what you give it later." : "One code for everything the team has, now and later."}
          </p>
        </div>
        <Esc onClick={close} />
      </div>
      <div className="modal-body">
        {inv?.state === "waiting" ? (
          <>
            <div className="invite-code team-code p-mono">{inv.code}</div>
            <div className="team-steps">
              <span className="p-label">in their app</span>
              <span className="p-desc">Teams, then <span style={{ color: "var(--text)" }}>Join with a code</span>.</span>
              <span className="p-label">in a terminal</span>
              <span>
                <CommandBox command={`portal team accept ${inv.code} --relay ${inv.relay}`} wrap />
                <span className="p-secondary team-hint">Makes them a Portal account if they have none.</span>
              </span>
            </div>
          </>
        ) : inv?.state === "joined" ? (
          <p className="p-desc">
            {reach.length > 0 ? `Their machines get ${andList(reach.map((r) => shortProject(r.project)))}. The team's page shows anything that isn't done yet.` : "The team has no projects yet: give it one next."}
          </p>
        ) : (
          <>
            {inv?.state === "failed" && <p className="p-desc" style={{ color: "var(--warn)" }}>The last invite ended: {inv.error}.</p>}
            <div>
              <div className="p-label" style={{ paddingBottom: 10 }}>whoever joins gets</div>
              {reach.length === 0 ? (
                <p className="p-desc team-none">No projects yet. They'll get those you give the team.</p>
              ) : (
                <div className="rows">
                  {reach.map((r) => (
                    <div key={r.vault_id} className="row team-gets">
                      <span style={{ fontWeight: 500 }}>{shortProject(r.project)}</span>
                      <span className={r.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{r.role}</span>
                      <Reads project={model.projects?.find((p) => p.vault_id === r.vault_id)} reads={r.reads} all={r.all} />
                    </div>
                  ))}
                </div>
              )}
            </div>
          </>
        )}
        <ErrorLine error={error} />
      </div>
      <div className="modal-foot">
        <span className="p-label">
          {inv?.state === "waiting"
            ? `waiting · works once, until ${new Date(inv.expires).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`
            : inv?.state === "joined"
              ? ""
              : "works once, for 10 minutes"}
        </span>
        <span style={{ flex: 1 }} />
        {inv?.state === "waiting" ? (
          <>
            <Button variant="ghost" onClick={cancel} disabled={busy}>{busy ? "Cancelling…" : "Cancel invite"}</Button>
            <Button onClick={close}>Close</Button>
          </>
        ) : inv?.state === "joined" ? (
          <>
            <Button variant="ghost" onClick={() => setAgain(true)}>Invite someone else</Button>
            {reach.length === 0 ? <Button onClick={() => open({ kind: "team-give", team: t.id })}>Give it a project</Button> : <Button onClick={close}>Done</Button>}
          </>
        ) : (
          <>
            <Button variant="ghost" onClick={close}>Cancel</Button>
            <Button onClick={start} disabled={busy}>{busy ? "Creating…" : "Create invite code"}</Button>
          </>
        )}
      </div>
    </Modal>
  );
}

// ---- join ----

/** The code in what someone pasted: itself, or the whole command. */
function parseCode(s: string): { code: string; relay?: string } {
  const m = s.match(/accept\s+(\S+)/);
  return { code: (m ? m[1] : s).trim().replace(/\s+/g, "-"), relay: s.match(/--relay[=\s]+(\S+)/)?.[1] };
}

function Join({ model, status, go, close, refresh }: Props<"join">) {
  const [typed, setTyped] = useState("");
  const [name, setName] = useState(model.person ?? "");
  const [offer, setOffer] = useState<JoinOffer | null>(null);
  const [accepted, setAccepted] = useState(false);
  const [busy, setBusy] = useState<"look" | "join" | null>(null);
  const [error, setError] = useState<string | null>(null);
  // Closing without an answer says no, so the other side isn't left waiting.
  const open = useRef<string | null>(null);
  useEffect(
    () => () => {
      if (open.current) api.decideJoin(open.current, false).catch(() => undefined);
    },
    [],
  );
  const { code, relay } = parseCode(typed);
  const ok = code !== "" && name.trim() !== "";
  const look = async () => {
    setError(null);
    const bare = (u: string) => u.replace(/\/+$/, "");
    if (relay && bare(relay) !== bare(status.relay)) {
      setError(`That invite is on the relay ${relay}, and this machine uses ${status.relay}. Accept it on a machine that uses that one.`);
      return;
    }
    setBusy("look");
    try {
      const o = await api.beginJoin(code, name.trim());
      open.current = o.id;
      setOffer(o);
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(null);
    }
  };
  const join = async () => {
    setBusy("join");
    setError(null);
    const id = offer!.id;
    open.current = null;
    try {
      await api.decideJoin(id, true);
      setAccepted(true);
      refresh();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(null);
    }
  };
  // Once the inviter's machine has let this account in, it's in the model.
  const team = offer?.team && accepted ? model.teams?.find((t) => t.name === offer.team) : undefined;
  const project = offer?.project && accepted ? model.projects?.find((p) => p.id === offer.project) : undefined;
  const what = offer?.team ?? (offer?.project ? shortProject(offer.project) : "");

  if (offer && accepted) {
    const there = team || project;
    return (
      <Modal width={520} onClose={close}>
        <div className="modal-head">
          <div>
            <h2 className="modal-title">{there ? `You're in ${what}` : `Joining ${what}`}</h2>
            <p className="p-desc">
              {there
                ? team
                  ? "Its projects arrive as the machines that run them let you in."
                  : "Your clones of it get their files on the next sync."
                : `Waiting for ${offer.from}'s machine to let you in. You can close this: it goes on by itself.`}
            </p>
          </div>
          <Esc onClick={close} />
        </div>
        <div className="modal-foot" style={{ borderTop: 0 }}>
          <span style={{ flex: 1 }} />
          {there ? (
            <Button
              onClick={() => {
                go(team ? { view: "team", id: team.id } : { view: "project", id: project!.id });
                close();
              }}
            >
              Open {what}
            </Button>
          ) : (
            <Button variant="ghost" onClick={close}>Close</Button>
          )}
        </div>
      </Modal>
    );
  }

  if (offer) {
    const gives = offer.team ? (offer.projects ?? []) : [{ project: offer.project ?? "", role: offer.role ?? "" }];
    return (
      <Modal width={560} onClose={close}>
        <div className="modal-head">
          <div>
            <h2 className="modal-title">Join {what}?</h2>
            <p className="p-desc">
              {offer.from} invites you{offer.owner_name && offer.owner_name !== offer.from ? `. It's ${offer.owner_name}'s.` : "."}
            </p>
          </div>
          <Esc onClick={close} />
        </div>
        <div className="modal-body">
          <div>
            <div className="p-label" style={{ paddingBottom: 10 }}>you get</div>
            {gives.length === 0 ? (
              <p className="p-desc team-none">No projects yet. You'll get those the team is given.</p>
            ) : (
              <div className="rows">
                {gives.map((g) => (
                  <div key={g.project} className="row team-gets">
                    <span style={{ fontWeight: 500 }} title={g.project}>{shortProject(g.project)}</span>
                    <span className={g.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{g.role}</span>
                    {"envs" in g && g.envs?.length ? <Reads reads={g.envs} all={false} /> : <span className="p-secondary">every open environment</span>}
                  </div>
                ))}
              </div>
            )}
            {(offer.more ?? 0) > 0 && <p className="p-secondary" style={{ marginTop: 10 }}>and {offer.more} more</p>}
          </div>
          <p className="p-secondary team-wrap">
            On all your machines{offer.team ? ", with the projects it's given later" : ""}. Your own projects stay yours: {offer.from} can't see them.
          </p>
          <ErrorLine error={error} />
        </div>
        <div className="modal-foot">
          <span style={{ flex: 1 }} />
          <Button variant="ghost" onClick={close} disabled={busy !== null}>Not now</Button>
          <Button onClick={join} disabled={busy !== null}>{busy ? "Joining…" : `Join ${what}`}</Button>
        </div>
      </Modal>
    );
  }

  return (
    <Modal width={520} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">Join with a code</h2>
          <p className="p-desc">For a team or a project. You see what it is before you join.</p>
        </div>
        <Esc onClick={close} />
      </div>
      <form
        className="modal-body"
        onSubmit={(e) => {
          e.preventDefault();
          if (ok && !busy) look();
        }}
      >
        <div className="team-field">
          <label className="p-label" htmlFor="join-code">invite code</label>
          <input id="join-code" className="input team-code-input" autoFocus autoComplete="off" autoCapitalize="off" spellCheck={false} placeholder="the code they sent you" value={typed} onChange={(e) => setTyped(e.target.value)} />
        </div>
        <div className="team-field">
          <label className="p-label" htmlFor="join-as">your name</label>
          <input id="join-as" className="input" autoComplete="off" spellCheck={false} maxLength={60} value={name} onChange={(e) => setName(e.target.value)} />
          <span className="p-secondary">How they'll see you.</span>
        </div>
        <ErrorLine error={error} />
        <button type="submit" hidden />
      </form>
      <div className="modal-foot">
        <span style={{ flex: 1 }} />
        <Button variant="ghost" onClick={close}>Cancel</Button>
        <Button onClick={look} disabled={!ok || busy !== null}>{busy ? "Checking…" : "Continue"}</Button>
      </div>
    </Modal>
  );
}

// ---- give a project ----

function Give({ overlay, model, open, close, refresh }: Props<"team-give">) {
  const teams = (model.teams ?? []).filter((t) => t.runs && !t.deleted);
  const projects = (model.projects ?? []).filter(runsProject);
  const [teamID, setTeam] = useState(overlay.team ?? (teams.length === 1 ? teams[0].id : undefined));
  const free = projects.filter((p) => overlay.vault || !p.team?.teams?.some((g) => g.id === teamID));
  const [vault, setVault] = useState(overlay.vault ?? (free.length === 1 ? free[0].vault_id : undefined));
  const team = model.teams?.find((t) => t.id === teamID);
  const project = projects.find((p) => p.vault_id === vault);
  const had = project?.team?.teams?.find((g) => g.id === teamID);
  const [role, setRole] = useState<"writer" | "reader">(had?.role ?? "writer");
  const [limited, setLimited] = useState(had ? !had.all : false);
  const [chosen, setChosen] = useState<string[]>(had && !had.all ? had.reads : []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<TeamChanged | null>(null);
  const shown = useShown(model, refresh);

  const envs = project?.envs?.list ?? [];
  const reads = envs.filter((e) => e.name === DEV || (limited ? chosen.includes(e.name) : !e.restricted)).map((e) => e.name);
  const not = envs.filter((e) => !reads.includes(e.name)).map((e) => e.name);
  const runners = team ? andList(team.people.filter((p) => p.role !== "member").map((p) => (p.account === team.me ? "you" : p.name))) : "";
  const save = async () => {
    setBusy(true);
    setError(null);
    try {
      const res = await api.team({ action: "give", team: teamID!, vault_id: vault!, role, limited, envs: limited ? chosen.filter((n) => n !== DEV && envs.some((e) => e.name === n)) : undefined });
      await shown();
      if (had && Object.keys(res.exposed ?? {}).length > 0) setDone(res);
      else close();
    } catch (e) {
      setError(errText(e));
      setBusy(false);
    }
  };
  if (done)
    return (
      <Modal width={560} onClose={close}>
        <div className="modal-head">
          <div>
            <h2 className="modal-title">{team?.name} has less of {project?.name}</h2>
            <p className="p-desc">What it no longer reads is on a new key.</p>
          </div>
          <Esc onClick={close} />
        </div>
        <div className="modal-body">
          <Outcome done={done} />
        </div>
        <div className="modal-foot">
          <span style={{ flex: 1 }} />
          <Button onClick={close}>Done</Button>
        </div>
      </Modal>
    );
  const title = had
    ? `What ${team?.name} gets of ${project?.name}`
    : overlay.team
      ? `Give ${team?.name} a project`
      : overlay.vault
        ? `Give a team ${project?.name}`
        : "Give a team a project";
  return (
    <Modal width={620} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">{title}</h2>
          <p className="p-desc">
            {had ? "Changes apply to everyone in the team." : "Everyone in the team gets it, and so does whoever joins later."}
          </p>
        </div>
        <Esc onClick={close} />
      </div>
      <div className="modal-body">
        {!overlay.team && (
          <div className="form-row team-form">
            <span className="p-label" style={{ paddingTop: 13 }}>team</span>
            <div className="choices">
              {teams.map((t) => (
                <button key={t.id} className="choice choice-button" role="radio" aria-checked={teamID === t.id} onClick={() => setTeam(t.id)}>
                  <span className={teamID === t.id ? "radio radio-on" : "radio"} />
                  <span style={{ fontWeight: 500 }}>{t.name}</span>
                  <span style={{ flex: 1 }} />
                  <span className="p-label">{plural(t.people.length, "person", "people")}</span>
                </button>
              ))}
            </div>
          </div>
        )}
        {!overlay.vault && (
          <div className="form-row team-form">
            <span className="p-label" style={{ paddingTop: 13 }}>project</span>
            {free.length === 0 ? (
              <p className="p-desc team-none">
                {projects.length === 0 ? "You don't run a project yet. Only a project's owner or an admin can give it to a team." : `${team?.name ?? "The team"} has every project you run.`}
              </p>
            ) : (
              <div className="choices team-choices">
                {free.map((p) => (
                  <button
                    key={p.vault_id}
                    className="choice choice-button"
                    role="radio"
                    aria-checked={vault === p.vault_id}
                    onClick={() => {
                      setVault(p.vault_id);
                      setChosen([]);
                    }}
                  >
                    <span className={vault === p.vault_id ? "radio radio-on" : "radio"} />
                    <span style={{ fontWeight: 500 }}>{p.name}</span>
                    <span style={{ flex: 1 }} />
                    <span className="p-label">{plural(p.envs?.list.length ?? 1, "environment")}</span>
                  </button>
                ))}
              </div>
            )}
          </div>
        )}
        {project && team && (
          <>
            <div className="form-row team-form">
              <span className="p-label" style={{ paddingTop: 8 }}>as</span>
              <div className="team-pick">
                <Segmented
                  label="Role"
                  value={role}
                  options={[
                    { value: "writer", label: "writers" },
                    { value: "reader", label: "readers" },
                  ]}
                  onChange={setRole}
                />
                <span className="p-secondary team-wrap">{role === "writer" ? "They share edits with everyone in the project." : "They receive values. Their edits stay on their machines."}</span>
              </div>
            </div>
            <div className="form-row team-form">
              <span className="p-label" style={{ paddingTop: 8 }}>environments</span>
              <div>
                <Segmented
                  label="Environments"
                  value={limited ? "some" : "all"}
                  options={[
                    { value: "all", label: "every open one" },
                    { value: "some", label: "only those I choose" },
                  ]}
                  onChange={(v) => {
                    setLimited(v === "some");
                    if (v === "some" && chosen.length === 0) setChosen(envs.filter((e) => !e.restricted && !e.locked).map((e) => e.name));
                  }}
                />
                <div className="choices" style={{ marginTop: 12 }}>
                  {envs.map((e) => {
                    const dev = e.name === DEV;
                    const on = reads.includes(e.name);
                    const fixed = dev || !limited || !!e.locked;
                    return (
                      <label key={e.name} className="choice team-env">
                        <Checkbox
                          label={e.name}
                          checked={on}
                          disabled={fixed}
                          onChange={(v) => setChosen(v ? [...chosen, e.name] : chosen.filter((n) => n !== e.name))}
                        />
                        <EnvTag name={e.name} restricted={e.restricted} dim={!on} />
                        <span style={{ flex: 1 }} />
                        <span className="p-secondary">
                          {dev ? "always included: it holds the project itself" : e.locked ? "this machine can't read it" : !limited && e.restricted ? "restricted: only if you choose it" : ""}
                        </span>
                      </label>
                    );
                  })}
                </div>
              </div>
            </div>
            <div className="team-sum">
              <StatusSquare tone="ok" />
              <span>
                {team.name} will read <b>{andList(reads)}</b>
                {not.length > 0 ? <>, and not <b>{andList(not)}</b></> : null}. Environments you add later are {limited ? "left out until you choose them" : "included, unless you restrict them"}.
              </span>
              <span className="p-secondary team-sum-note">
                From now on, whoever runs {team.name} ({runners}) decides who that is.
              </span>
            </div>
          </>
        )}
        <ErrorLine error={error} />
      </div>
      <div className="modal-foot">
        <span className="p-label">{team ? `${plural(team.people.length, "person", "people")} in ${team.name}` : ""}</span>
        <span style={{ flex: 1 }} />
        {teams.length === 0 && !overlay.team ? (
          <Button onClick={() => open({ kind: "new-team", vault: overlay.vault })}>Create a team</Button>
        ) : (
          <>
            <Button variant="ghost" onClick={close}>Cancel</Button>
            <Button onClick={save} disabled={!project || !team || busy}>
              {busy ? (had ? "Saving…" : "Giving…") : had ? "Save" : project ? `Give ${project.name}` : "Give project"}
            </Button>
          </>
        )}
      </div>
    </Modal>
  );
}

// ---- take back ----

/** What people could read until now, and what isn't done yet. */
export function Outcome({ done }: { done: TeamChanged }) {
  const exposed = Object.entries(done.exposed ?? {}).sort(([a], [b]) => a.localeCompare(b));
  const pending = done.pending ?? [];
  return (
    <>
      {pending.length > 0 && (
        <div>
          <div className="p-label" style={{ paddingBottom: 10, color: "var(--warn)" }}>not done yet: Portal tries again at every sync</div>
          <div className="rows">
            {pending.map((p) => (
              <div key={p.project} className="row team-exposed">
                <span className="team-exposed-name">{shortProject(p.project)}</span>
                <span className="p-desc">{p.why}</span>
              </div>
            ))}
          </div>
        </div>
      )}
      {exposed.length > 0 && (
        <div>
          <div className="p-label team-wrap" style={{ paddingBottom: 10 }}>they may have read these: change them where they come from</div>
          <div className="rows">
            {exposed.map(([project, keys]) => (
              <div key={project} className="row team-exposed">
                <span className="team-exposed-name">{shortProject(project)}</span>
                <span className="keychips">
                  {keys.map((k) => (
                    <Chip key={k} tone="empty">{k || "whole file"}</Chip>
                  ))}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}
      {exposed.length === 0 && pending.length === 0 && <p className="p-desc">No one lost anything they read, so there's nothing to change.</p>}
    </>
  );
}

/** What's left to someone of a project once they're out of a team: nothing,
 *  or all but these environments, which only this team gives them (those in
 *  maybe, unless they were also let into them by name). */
function leftWithout(model: Model, vault: string, team: string, account: string): { lose: string[]; maybe: string[] } | null {
  const p = model.projects?.find((x) => x.vault_id === vault);
  const th = p?.team?.through?.find((x) => x.account === account);
  const others = th?.teams.filter((t) => t.id !== team) ?? [];
  if (!th || th.out || (!th.direct && others.length === 0)) return null;
  const given = (id: string) => p?.team?.teams?.find((t) => t.id === id)?.reads ?? [];
  const alone = given(team).filter((e) => !others.some((t) => given(t.id).includes(e)));
  if (!th.direct) return { lose: alone, maybe: [] };
  if (th.direct === "admin") return { lose: [], maybe: [] };
  return { lose: [], maybe: alone.filter((e) => p?.envs?.list.find((x) => x.name === e)?.restricted) };
}

function TakeBack({ overlay: o, model, go, close, refresh }: Props<"team-take" | "team-remove" | "team-delete">) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<TeamChanged | null>(null);
  const shown = useShown(model, refresh);
  // Kept as it was when the dialog opened: the team may be gone after.
  const [team] = useState<Team | undefined>(() => model.teams?.find((t) => t.id === o.team));
  const [before] = useState(model);
  const person = o.kind === "team-remove" ? team?.people.find((p) => p.account === o.account) : undefined;
  const reach = team?.projects ?? [];
  const name = team?.name ?? (o.kind === "team-take" ? o.name : "");
  const project = o.kind === "team-take" ? (model.projects?.find((p) => p.vault_id === o.vault)?.name ?? "the project") : "";

  const run = async () => {
    setBusy(true);
    setError(null);
    try {
      const res = await api.team(
        o.kind === "team-take"
          ? { action: "take", team: o.team, vault_id: o.vault }
          : o.kind === "team-remove"
            ? { action: "remove", team: o.team, member: o.account }
            : { action: "delete", team: o.team },
      );
      await shown();
      setDone(res);
    } catch (e) {
      setError(errText(e));
      setBusy(false);
    }
  };
  const end = () => {
    if (done && o.kind === "team-delete") go({ view: "team" });
    close();
  };

  let title: string, desc: string, verb: string, doing: string, ended: string;
  const lose: string[] = [];
  const keep: string[] = [];
  const maybe: string[] = [];
  if (o.kind === "team-remove") {
    for (const r of reach) {
      const left = leftWithout(before, r.vault_id, o.team, o.account);
      const short = shortProject(r.project);
      if (!left) lose.push(short);
      else {
        keep.push(short);
        if (left.lose.length) lose.push(`${short}'s ${andList(left.lose)}`);
        if (left.maybe.length) maybe.push(`${short}'s ${andList(left.maybe)}`);
      }
    }
    title = `Take ${person?.name} out of ${name}?`;
    desc = "They lose what only this team gives them.";
    [verb, doing, ended] = [`Take ${person?.name} out`, "Taking out…", `${person?.name} is out of ${name}`];
  } else if (o.kind === "team-delete") {
    lose.push(...reach.map((r) => shortProject(r.project)));
    title = `Delete ${name}?`;
    desc = "The projects stay. The people lose what only this team gives them.";
    [verb, doing, ended] = ["Delete team", "Deleting…", `${name} is deleted`];
  } else {
    lose.push(project);
    title = `Take ${project} off ${name}?`;
    desc = `Those who have it only through ${name} lose it.`;
    [verb, doing, ended] = [`Take ${project} off`, "Taking off…", `${name} no longer has ${project}`];
  }
  const others = (team?.people.length ?? 2) > 1;
  return (
    <Modal width={560} onClose={end}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">{done ? ended : title}</h2>
          <p className="p-desc">
            {!done ? desc : done.rotated?.length ? `On a new key: ${andList(done.rotated.map((r) => r.split(" · ").map((x, i) => (i ? x : shortProject(x))).join(" ")))}.` : done.pending?.length ? "Not everything is done yet." : "No key had to change."}
          </p>
        </div>
        <Esc onClick={end} />
      </div>
      <div className="modal-body">
        {done ? (
          <Outcome done={done} />
        ) : (
          <ul className="consequences">
            {lose.length > 0 && others && (
              <li>
                <StatusSquare tone="ok" />
                <span>
                  {o.kind === "team-remove" ? `They lose ${andList(lose)}, and ${lose.length === 1 ? "it moves" : "those move"} to a new key.` : `${andList(lose)} ${lose.length === 1 ? "moves" : "move"} to a new key they don't have.`}
                </span>
              </li>
            )}
            {maybe.length > 0 && (
              <li>
                <StatusSquare tone="ok" />
                <span>They lose {andList(maybe)} too, unless they were let in there by name.</span>
              </li>
            )}
            {keep.length > 0 && (
              <li>
                <StatusSquare tone="empty" />
                <span>They {lose.length > 0 ? "stay in" : "keep"} {andList(keep)}: they're also in {keep.length === 1 ? "it" : "those"} by name or through another team.</span>
              </li>
            )}
            {o.kind !== "team-remove" && others && (
              <li>
                <StatusSquare tone="empty" />
                <span>Anyone also in {lose.length === 1 ? "it" : "them"} by name, or through another team, stays.</span>
              </li>
            )}
            {lose.length > 0 && others ? (
              <li>
                <StatusSquare tone="warn" />
                <span>What they already read, they've seen. Portal lists it next, so you can change it where it comes from.</span>
              </li>
            ) : (
              lose.length + keep.length === 0 && (
                <li>
                  <StatusSquare tone="empty" />
                  <span>The team has no projects, so nothing changes hands.</span>
                </li>
              )
            )}
            {lose.length > 0 && !others && (
              <li>
                <StatusSquare tone="empty" />
                <span>You're the only one in it, so no one loses anything.</span>
              </li>
            )}
            {o.kind === "team-delete" && (
              <li>
                <StatusSquare tone="danger" />
                <span>A deleted team can't be brought back.</span>
              </li>
            )}
          </ul>
        )}
        <ErrorLine error={error} />
      </div>
      <div className="modal-foot">
        <span style={{ flex: 1 }} />
        {done ? (
          <Button onClick={end}>Done</Button>
        ) : (
          <>
            <Button variant="ghost" onClick={close}>Cancel</Button>
            <Button variant="danger" onClick={run} disabled={busy}>{busy ? doing : verb}</Button>
          </>
        )}
      </div>
    </Modal>
  );
}
