import { useState } from "react";
import { Busy, Button, SectionHeader, StatusSquare, Waiting } from "@portal/ui";
import type { Route } from "../App";
import { type Model, type Project, type Role, type Team, type TeamReach, ago, api, plural, shortProject } from "../api";
import { CommandBox, ErrorLine, Segmented, Stat, Topbar } from "./common";
import { EnvTag, andList } from "./Project";
import { type TeamOverlay, Reads, errText, runsProject } from "./TeamDialogs";

type Tab = "teams" | "people" | "machines" | "restricted";

/** Teams: people given projects together (SYNC-RULES §4.11). With an id, one
 *  team; without, all of them, and everyone else you share a project with. */
export function TeamView({
  model,
  id,
  go,
  open,
  refresh,
}: {
  model: Model;
  id?: string;
  go: (r: Route) => void;
  open: (o: TeamOverlay) => void;
  refresh: () => Promise<void>;
}) {
  const team = id ? model.teams?.find((t) => t.id === id) : undefined;
  return team ? <TeamPage key={team.id} team={team} model={model} go={go} open={open} refresh={refresh} /> : <Teams model={model} go={go} open={open} />;
}

function Teams({ model, go, open }: { model: Model; go: (r: Route) => void; open: (o: TeamOverlay) => void }) {
  const [tab, setTab] = useState<Tab>("teams");
  const teams = model.teams ?? [];
  const projects = (model.projects ?? []).filter((p) => p.team);
  const requests = projects.flatMap((p) => (p.team?.manages ? (p.team.requests ?? []).map((r) => ({ ...r, project: p })) : []));
  // Shared: with someone in it. A project only asked for isn't yet.
  const shared = projects.filter((p) => p.team!.members.length > 0 || !p.team!.mine);
  const all = peopleOf(shared);
  const humans = all.filter((p) => !p.service);
  const services = all.filter((p) => p.service);
  // Restricted environments: who of the team reads each (SYNC-RULES §4.10).
  const restricted = shared.flatMap((p) => (p.envs?.list ?? []).filter((e) => e.restricted).map((e) => ({ project: p, env: e })));
  const tabs: [Tab, string, number][] = [
    ["teams", "Teams", teams.length],
    ["people", "People", humans.filter((p) => !p.me).length],
    ["machines", "Service machines", services.length],
    ["restricted", "Restricted environments", restricted.length],
  ];
  return (
    <>
      <Topbar crumbs={["teams"]}>
        {(teams.length > 0 || tab !== "teams") && (
          <>
            <Button variant="ghost" onClick={() => open({ kind: "join" })}>
              Join with a code
            </Button>
            <Button onClick={() => open({ kind: "new-team" })}>Create team</Button>
          </>
        )}
      </Topbar>
      <div className="content">
        <div className="heading">
          <h1 className="p-title">Teams</h1>
          <p className="p-desc">People you work with, and what they can read.</p>
        </div>

        {requests.length > 0 && (
          <section>
            <SectionHeader index="?" tone="warn" title="Asking to join" hint="answer in the project's People tab" />
            <div className="rows">
              {requests.map((r) => (
                <div key={`${r.project.vault_id}:${r.account}`} className="row">
                  <span className="person-mark">{r.name.slice(0, 1).toUpperCase()}</span>
                  <span style={{ fontWeight: 500 }}>{r.name}</span>
                  <span className="p-label">{r.account.slice(0, 8)}</span>
                  <span className="p-secondary">wants {r.project.name} · {ago(r.at)}</span>
                  <span style={{ flex: 1 }} />
                  <Button variant="ghost" onClick={() => go({ view: "project", id: r.project.id })}>
                    Review →
                  </Button>
                </div>
              ))}
            </div>
          </section>
        )}

        <div className="tabs" role="tablist">
          {tabs.map(([id, label, n]) => (
            <button key={id} role="tab" aria-selected={tab === id} className={tab === id ? "tab tab-on" : "tab"} onClick={() => setTab(id)}>
              {label}
              <span className="p-label">{n}</span>
            </button>
          ))}
        </div>

        {tab === "teams" &&
          (teams.length === 0 ? (
            <div className="team-empty">
              <h2 className="modal-title">Give people several projects at once</h2>
              <p className="p-desc">
                A team is a name, its people and its projects. Invite someone once, and they get every project the team has, including the ones you
                give it later. You choose which environments it reads.
              </p>
              <div className="team-empty-actions">
                <Button onClick={() => open({ kind: "new-team" })}>Create team</Button>
                <Button variant="ghost" onClick={() => open({ kind: "join" })}>
                  Join with a code
                </Button>
              </div>
            </div>
          ) : (
            <div className="table">
              <div className="table-head table-teams">
                <span className="p-label">team</span>
                <span className="p-label">people</span>
                <span className="p-label">projects</span>
                <span />
              </div>
              {teams.map((t) => (
                <TeamRow key={t.id} team={t} onClick={() => go({ view: "team", id: t.id })} />
              ))}
            </div>
          ))}

        {tab === "people" && <People shared={shared} people={humans} go={go} />}
        {tab === "machines" && <ServiceMachines people={services} go={go} />}
        {tab === "restricted" && <Restricted items={restricted} go={go} />}
      </div>
    </>
  );
}

function TeamRow({ team: t, onClick }: { team: Team; onClick: () => void }) {
  const undone = t.projects.filter((r) => r.undone);
  const names = t.people.map((p) => (p.account === t.me ? "you" : p.name));
  return (
    <button className="table-row table-teams row-button" onClick={onClick}>
      <span className="team-cell">
        <span style={{ fontWeight: 500 }} className="team-name">{t.name}</span>
        {t.role !== "member" && <span className={t.role === "owner" ? "kept-chip kept-chip-here" : "kept-chip role-source"}>{t.role}</span>}
      </span>
      <span className="p-secondary team-clip">{names.length > 3 ? `${names.slice(0, 2).join(", ")} and ${names.length - 2} more` : andList(names)}</span>
      <span className="team-clip">{t.projects.length ? t.projects.map((r) => shortProject(r.project)).join(", ") : <span className="p-secondary">none yet</span>}</span>
      <span className="team-state">
        {t.deleted ? (
          <span className="p-label" style={{ color: "var(--warn)" }}>deleting</span>
        ) : undone.length > 0 || t.error ? (
          <span className="p-label" style={{ color: "var(--warn)" }}>not done yet</span>
        ) : t.invite?.state === "waiting" ? (
          <span className="p-label">invite open</span>
        ) : null}
        <span className="p-label row-arrow">→</span>
      </span>
    </button>
  );
}

// ---- one team ----

function TeamPage({ team: t, model, go, open, refresh }: { team: Team; model: Model; go: (r: Route) => void; open: (o: TeamOverlay) => void; refresh: () => Promise<void> }) {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [renaming, setRenaming] = useState<string | null>(null);
  const runs = t.runs && !t.deleted;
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
  const rename = async () => {
    const name = renaming?.trim();
    if (!name || name === t.name) return setRenaming(null);
    if (await run("rename", () => api.team({ action: "rename", team: t.id, name }))) setRenaming(null);
  };
  // Teams this person can give: projects they run that it doesn't have.
  const giveable = (model.projects ?? []).filter((p) => runsProject(p) && !t.projects.some((r) => r.vault_id === p.vault_id));
  const inv = t.invite?.state === "waiting" ? t.invite : undefined;
  const ownerName = t.owner_name || "its owner";
  const whose = t.mine ? "You own it" : t.role === "admin" ? `${ownerName}'s team, you're an admin` : `${ownerName}'s team`;
  return (
    <>
      <Topbar crumbs={["teams", t.name]}>
        <Button variant="ghost" onClick={() => go({ view: "team" })}>
          All teams
        </Button>
        {runs && <Button onClick={() => open({ kind: "team-invite", team: t.id })}>Invite</Button>}
      </Topbar>
      <div className="content">
        <div className="heading">
          {renaming !== null ? (
            <form
              className="team-rename"
              onSubmit={(e) => {
                e.preventDefault();
                rename();
              }}
            >
              <input className="input" aria-label="Team name" autoFocus maxLength={60} spellCheck={false} value={renaming} onChange={(e) => setRenaming(e.target.value)} />
              <Button type="submit" disabled={!renaming.trim()} busy={busy === "rename"} busyLabel="Renaming…">Rename</Button>
              <Button variant="ghost" onClick={() => setRenaming(null)} disabled={busy === "rename"}>Cancel</Button>
            </form>
          ) : (
            <h1 className="p-title team-title">{t.name}</h1>
          )}
          <p className="p-desc">
            {t.deleted ? "Deleted. It stays here until every project has left it." : whose}
            {!t.deleted && (
              <>
                <span className="dot-sep">·</span>
                {plural(t.people.length, "person", "people")}
                <span className="dot-sep">·</span>
                {plural(t.projects.length, "project")}
              </>
            )}
          </p>
          <ErrorLine error={error ?? t.error} />
        </div>

        {!t.deleted && (
          <section>
            <SectionHeader index="01" tone="brand" title="People" />
            <div className="rows">
              {t.people.map((p) => {
                const me = p.account === t.me;
                const canRemove = runs && !me && p.role !== "owner" && (t.mine || p.role !== "admin");
                return (
                  <div key={p.account} className="row team-person">
                    <span className="person-mark">{p.name.slice(0, 1).toUpperCase()}</span>
                    <span style={{ fontWeight: 500 }} className="team-name">{p.name}</span>
                    {me && <span className="p-secondary">you</span>}
                    <span className="p-label">{p.account.slice(0, 8)}</span>
                    <span style={{ flex: 1 }} />
                    {t.mine && p.role !== "owner" && runs ? (
                      <Segmented
                        label={`${p.name}'s role in the team`}
                        title="An admin invites and removes people. It says nothing about projects."
                        value={p.role as "admin" | "member"}
                        options={[
                          { value: "admin", label: "admin" },
                          { value: "member", label: "member" },
                        ]}
                        disabled={busy !== null}
                        busy={busy === p.account ? (p.role === "admin" ? "member" : "admin") : null}
                        onChange={(role) => role !== p.role && run(p.account, () => api.team({ action: "role", team: t.id, member: p.account, role }))}
                      />
                    ) : (
                      <span className={p.role === "owner" ? "kept-chip kept-chip-here" : p.role === "admin" ? "kept-chip role-source" : "kept-chip"}>{p.role}</span>
                    )}
                    {canRemove && (
                      <button className="link danger-link" onClick={() => open({ kind: "team-remove", team: t.id, account: p.account })}>
                        Take out…
                      </button>
                    )}
                  </div>
                );
              })}
              {inv && (
                <div className="row team-person">
                  <span className="person-mark person-mark-off">?</span>
                  <span style={{ color: "var(--text-3)" }}>Open invite</span>
                  <Waiting />
                  <span className="p-mono">{inv.code}</span>
                  <span className="p-label">until {new Date(inv.expires).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>
                  <span style={{ flex: 1 }} />
                  <Button variant="ghost" onClick={() => open({ kind: "team-invite", team: t.id })}>
                    Show
                  </Button>
                </div>
              )}
              {runs && t.people.length === 1 && !inv && (
                <div className="row team-person">
                  <span className="person-mark person-mark-off">+</span>
                  <span className="p-secondary">Only you so far.</span>
                  <button className="link team-link" onClick={() => open({ kind: "team-invite", team: t.id })}>
                    Invite someone
                  </button>
                </div>
              )}
            </div>
          </section>
        )}

        <section>
          <SectionHeader
            index="02"
            tone="brand"
            title="Projects and environments"
            right={
              runs && t.projects.length > 0 && giveable.length > 0 ? (
                <span className="head-action">
                  <Button variant="ghost" onClick={() => open({ kind: "team-give", team: t.id })}>
                    Give a project
                  </Button>
                </span>
              ) : undefined
            }
          />
          {t.projects.length === 0 ? (
            <div className="empty agents-empty">
              <span className="p-secondary team-wrap">
                {!runs
                  ? "No projects yet. Those the team is given arrive on your machines by themselves."
                  : giveable.length > 0
                    ? "No projects yet. Give the team one, and everyone in it gets it."
                    : "No projects yet, and you don't run one to give it. A project's owner or admin can, if they also run this team."}
              </span>
              {runs && giveable.length > 0 && <Button onClick={() => open({ kind: "team-give", team: t.id })}>Give it a project</Button>}
            </div>
          ) : (
            <div className="rows">
              {t.projects.map((r) => (
                <ReachRow key={r.vault_id} reach={r} team={t} model={model} go={go} open={open} run={run} busy={busy} />
              ))}
            </div>
          )}
        </section>

        {runs && (
          <div className="team-foot">
            <button className="link team-link" onClick={() => setRenaming(t.name)}>
              Rename
            </button>
            {t.mine && (
              <button className="link danger-link" onClick={() => open({ kind: "team-delete", team: t.id })}>
                Delete team…
              </button>
            )}
          </div>
        )}
        {!t.runs && t.role === "member" && !t.deleted && (
          <p className="p-secondary team-wrap">
            {ownerName} runs this team. What it reads of a project is up to that project's admins.
          </p>
        )}
      </div>
    </>
  );
}

function ReachRow({
  reach: r,
  team: t,
  model,
  go,
  open,
  run,
  busy,
}: {
  reach: TeamReach;
  team: Team;
  model: Model;
  go: (r: Route) => void;
  open: (o: TeamOverlay) => void;
  run: (key: string, fn: () => Promise<unknown>) => Promise<boolean>;
  busy: string | null;
}) {
  const project = model.projects?.find((p) => p.vault_id === r.vault_id);
  const name = shortProject(r.project);
  const change = r.runs && t.runs && !t.deleted;
  const out = project?.team?.through?.filter((x) => x.out && x.teams.some((y) => y.id === t.id)) ?? [];
  return (
    <div className="team-reach">
      <div className="team-reach-line">
        {project ? (
          <button className="link team-reach-name" title={r.project} onClick={() => go({ view: "project", id: project.id })}>
            {name}
          </button>
        ) : (
          <span className="team-reach-name" title={r.project} style={{ color: "var(--text-3)" }}>{name}</span>
        )}
        {r.role && <span className={r.role === "reader" ? "kept-chip" : "kept-chip role-source"}>{r.role === "reader" ? "readers" : "writers"}</span>}
        {r.reads.length > 0 && <Reads project={project} reads={r.reads} all={r.all} />}
        <span className="team-reach-links">
          {change && (
            <button className="link team-link" onClick={() => open({ kind: "team-give", team: t.id, vault: r.vault_id })}>
              Change…
            </button>
          )}
          {r.runs && r.role && !t.deleted && (
            <button className="link danger-link" onClick={() => open({ kind: "team-take", team: t.id, name: t.name, vault: r.vault_id })}>
              Take off…
            </button>
          )}
        </span>
      </div>
      {r.undone && (
        <div className="team-note team-note-warn">
          <StatusSquare tone="warn" />
          <span>Not done yet: {r.undone}. Portal tries again at every sync.</span>
        </div>
      )}
      {out.map((x) => (
        <div key={x.account} className="team-note">
          <StatusSquare tone="empty" />
          <span>{x.name} is kept out of it: taken out of {name} by hand.</span>
          {r.runs && (
            <button className="link team-link" disabled={busy !== null} onClick={() => run(x.account, () => api.team({ action: "let-in", vault_id: r.vault_id, member: x.account }))}>
              <Busy on={busy === x.account}>Let back in</Busy>
            </button>
          )}
        </div>
      ))}
      <OlderNote older={r.older} />
    </div>
  );
}

/** Machines that run the project on a Portal from before teams. */
export function OlderNote({ older }: { older?: string[] }) {
  if (!older?.length) return null;
  return (
    <div className="team-note">
      <span className="kept-chip team-older">older portal</span>
      <span>
        {andList(older)} {older.length === 1 ? "runs" : "run"} a Portal from before teams. {older.length === 1 ? "It" : "They"} can't let people in or out when a team
        changes: update {older.length === 1 ? "it" : "them"}.
      </span>
    </div>
  );
}

// ---- everyone else ----

/** One person or service machine, with their place in each project. */
interface Person {
  account: string;
  name: string;
  service: boolean;
  me: boolean;
  in: { project: Project; role: Role }[];
}

/** Everyone this account shares a project with, across projects (T2). */
function peopleOf(shared: Project[]): Person[] {
  const people = new Map<string, Person>();
  const add = (account: string, name: string, project: Project, role: Role, service = false) => {
    const me = account === project.team?.me;
    const p = people.get(account) ?? { account, name, service, me, in: [] };
    p.in.push({ project, role });
    people.set(account, p);
  };
  for (const p of shared) {
    const t = p.team!;
    add(t.owner, t.owner_name || "owner", p, "owner");
    for (const m of t.members) add(m.account, m.name, p, m.role, m.service);
  }
  return [...people.values()].sort((a, b) => Number(b.me) - Number(a.me) || a.name.localeCompare(b.name));
}

function PersonRow({ person, go }: { person: Person; go: (r: Route) => void }) {
  return (
    <div className="table-row table-team">
      <span className="team-cell">
        <span className="person-mark">{person.name.slice(0, 1).toUpperCase()}</span>
        <span style={{ fontWeight: 500 }}>{person.name}</span>
        {person.me && <span className="p-secondary">you</span>}
        <span className="p-label">{person.account.slice(0, 8)}</span>
      </span>
      <span className="team-projects">
        {person.in.map(({ project, role }) => (
          <button key={project.vault_id} className="team-project" onClick={() => go({ view: "project", id: project.id })}>
            <span>{project.name}</span>
            <span className={role === "owner" ? "kept-chip kept-chip-here" : role === "reader" ? "kept-chip" : "kept-chip role-source"}>
              {person.service ? "service" : role}
            </span>
          </button>
        ))}
      </span>
    </div>
  );
}

function People({ shared, people, go }: { shared: Project[]; people: Person[]; go: (r: Route) => void }) {
  const clashes = shared.reduce((n, p) => n + (p.team?.clashes?.length ?? 0), 0);
  if (people.length === 0)
    return (
      <p className="p-secondary team-wrap">No one yet. Everyone you share a project with shows here, whether they came through a team or were invited to the project by name.</p>
    );
  return (
    <>
      <div className="stats">
        <Stat label="people" value={people.filter((p) => !p.me).length} note={`across ${plural(shared.length, "shared project")}`} />
        <Stat label="you run" value={shared.filter((p) => p.team?.manages).length} note="as owner or admin" />
        <Stat label="changed by the team" value={clashes} tone={clashes ? "warn" : undefined} note={clashes ? "mine or theirs, per key" : "nothing to settle"} />
      </div>
      <div className="table">
        <div className="table-head table-team">
          <span className="p-label">person</span>
          <span className="p-label">projects</span>
        </div>
        {people.map((p) => (
          <PersonRow key={p.account} person={p} go={go} />
        ))}
      </div>
    </>
  );
}

function ServiceMachines({ people, go }: { people: Person[]; go: (r: Route) => void }) {
  if (people.length === 0)
    return (
      <div className="empty agents-empty">
        <span className="p-secondary" style={{ whiteSpace: "normal" }}>
          None. A service machine is a CI runner or agent box that reads one project for its people, without secrets on its disk: commands run with{" "}
          <span className="p-mono">portal run</span>. Invite one in the project's People tab, or run this in the project.
        </span>
        <span style={{ width: 300, flexShrink: 0 }}>
          <CommandBox command="portal team invite --service" />
        </span>
      </div>
    );
  return (
    <div className="table">
      <div className="table-head table-team">
        <span className="p-label">machine</span>
        <span className="p-label">reads</span>
      </div>
      {people.map((p) => (
        <PersonRow key={p.account} person={p} go={go} />
      ))}
    </div>
  );
}

function Restricted({ items, go }: { items: { project: Project; env: NonNullable<Project["envs"]>["list"][number] }[]; go: (r: Route) => void }) {
  if (items.length === 0)
    return (
      <p className="p-secondary team-wrap">
        None in the projects you share. Restrict an environment in its People tab, and only the project's owner, its admins and those you grant read it.
      </p>
    );
  return (
    <div className="table">
      <div className="table-head table-team">
        <span className="p-label">environment</span>
        <span className="p-label">read by</span>
      </div>
      {items.map(({ project, env }) => (
        <div key={env.vault_id} className="table-row table-team">
          <span className="team-cell">
            <button className="team-project" onClick={() => go({ view: "project", id: project.id })}>
              <span>{project.name}</span>
              <EnvTag name={env.name} restricted />
            </button>
          </span>
          <span className="team-envs">
            {env.locked ? (
              <span className="p-secondary">{env.locked === "not let in" ? "you're not in it" : "not on this machine"}</span>
            ) : (
              (env.readers ?? []).map((r) => (
                <span key={r.account} className={r.role === "owner" || r.role === "admin" ? "kept-chip kept-chip-here" : "kept-chip"} title={`${r.name}: ${r.role}`}>
                  {r.name} · {r.role}
                </span>
              ))
            )}
          </span>
        </div>
      ))}
    </div>
  );
}
