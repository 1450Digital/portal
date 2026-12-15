import { Button, SectionHeader } from "@portal/ui";
import type { Route } from "../App";
import { type Model, type Project, type Role, ago, plural } from "../api";
import { CommandBox, Stat, Topbar } from "./common";
import { EnvTag } from "./Project";

/** One person or service machine, with their place in each project. */
interface Person {
  account: string;
  name: string;
  service: boolean;
  me: boolean;
  in: { project: Project; role: Role }[];
}

/** Everyone this account shares a project with, across projects (T2). */
export function TeamView({ model, go }: { model: Model; go: (r: Route) => void }) {
  const projects = (model.projects ?? []).filter((p) => p.team);
  // Shared: with someone in it. A project only asked for isn't yet.
  const shared = projects.filter((p) => p.team!.members.length > 0 || !p.team!.mine);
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
  const all = [...people.values()].sort((a, b) => Number(b.me) - Number(a.me) || a.name.localeCompare(b.name));
  const humans = all.filter((p) => !p.service);
  const services = all.filter((p) => p.service);
  const requests = projects.flatMap((p) => (p.team?.manages ? (p.team.requests ?? []).map((r) => ({ ...r, project: p })) : []));
  const clashes = shared.reduce((n, p) => n + (p.team?.clashes?.length ?? 0), 0);
  const runs = shared.filter((p) => p.team?.manages).length;
  // Restricted environments: who of the team reads each (SYNC-RULES §4.10).
  const restricted = shared.flatMap((p) => (p.envs?.list ?? []).filter((e) => e.restricted).map((e) => ({ project: p, env: e })));

  const row = (person: Person) => (
    <div key={person.account} className="table-row table-team">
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

  return (
    <>
      <Topbar crumbs={["team", "people"]} />
      <div className="content">
        <div className="heading">
          <h1 className="p-title">Team</h1>
          <p className="p-desc">
            Everyone you share a project with. Each project's owner and admins decide who is in it; a removal gives the project a new key.
          </p>
        </div>

        <div className="stats">
          <Stat label="people" value={humans.filter((p) => !p.me).length} note={`across ${plural(shared.length, "shared project")}`} />
          <Stat label="you run" value={runs} note="as owner or admin" />
          <Stat label="service machines" value={services.length} note="team-owned readers" />
          {requests.length > 0 ? (
            <Stat label="asking to join" value={requests.length} tone="warn" note={requests[0].name} />
          ) : (
            <Stat label="changed by the team" value={clashes} tone={clashes ? "warn" : undefined} note={clashes ? "mine or theirs, per key" : "nothing to settle"} />
          )}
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

        <section>
          <SectionHeader index="01" tone="brand" title="People" hint={plural(humans.length, "person", "people")} />
          {humans.length === 0 ? (
            <div className="empty agents-empty">
              <span className="p-secondary" style={{ whiteSpace: "normal" }}>
                No one yet. Open a project's People tab and create an invite code, or run this in the project. A teammate who has your code needs no
                account first.
              </span>
              <span style={{ width: 300, flexShrink: 0 }}>
                <CommandBox command="portal team invite --role writer" />
              </span>
            </div>
          ) : (
            <div className="table">
              <div className="table-head table-team">
                <span className="p-label">person</span>
                <span className="p-label">projects</span>
              </div>
              {humans.map(row)}
            </div>
          )}
        </section>

        <section>
          <SectionHeader index="02" tone="agent" title="Service machines" hint="CI runners and agent boxes the team owns" />
          {services.length === 0 ? (
            <div className="empty agents-empty">
              <span className="p-secondary" style={{ whiteSpace: "normal" }}>
                None. A service machine reads a project for the team without secrets on its disk: commands run with{" "}
                <span className="p-mono">portal run</span>. Remove one and the project gets a new key.
              </span>
              <span style={{ width: 300, flexShrink: 0 }}>
                <CommandBox command="portal team invite --service" />
              </span>
            </div>
          ) : (
            <div className="table">
              <div className="table-head table-team">
                <span className="p-label">machine</span>
                <span className="p-label">reads</span>
              </div>
              {services.map(row)}
            </div>
          )}
        </section>

        {restricted.length > 0 && (
          <section>
            <SectionHeader index="03" tone="warn" title="Restricted environments" hint="read by the owner, the admins and those granted" />
            <div className="table">
              <div className="table-head table-team">
                <span className="p-label">environment</span>
                <span className="p-label">read by</span>
              </div>
              {restricted.map(({ project, env }) => (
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
          </section>
        )}
      </div>
    </>
  );
}
