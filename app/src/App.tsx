import { Activity as ActivityIcon, Bot, ChevronsUpDown, Plus, Server, Settings as SettingsIcon, Users } from "lucide-react";
import { useEffect, useState } from "react";
import { Logo, StatusSquare } from "@portal/ui";
import { type ConflictRef, type Machine, type Model, type Project, useAppUpdate, useDaemon } from "./api";
import { RemoveMachine } from "./screens/RemoveMachine";
import { AgentsView } from "./screens/Agents";
import { DeleteProject } from "./screens/DeleteProject";
import { MachineDialog } from "./screens/MachineDialog";
import { NewSession } from "./screens/NewSession";
import { AddMachine } from "./screens/AddMachine";
import { ActivityView } from "./screens/Activity";
import { ConflictDialog } from "./screens/Conflict";
import { Fleet } from "./screens/Fleet";
import { NotRunning } from "./screens/NotRunning";
import { Onboarding } from "./screens/Onboarding";
import { ProjectView } from "./screens/Project";
import { SettingsView } from "./screens/Settings";
import { TeamView } from "./screens/Team";
import { TeamDialogs, type TeamOverlay } from "./screens/TeamDialogs";

export type Route =
  | { view: "fleet" }
  | { view: "activity" }
  | { view: "agents" }
  | { view: "team"; id?: string }
  | { view: "settings" }
  | { view: "project"; id: string };

export type Overlay =
  | { kind: "add-machine" }
  | { kind: "conflict"; ref: ConflictRef }
  | { kind: "import" }
  | { kind: "remove"; machine: Machine }
  | { kind: "machine"; machine: Machine }
  | { kind: "delete-project"; project: Project }
  | { kind: "new-session" }
  | TeamOverlay
  | null;

const SKIPPED_IMPORT = "portal.onboarding.skipped";

export function App() {
  const [daemon, refresh] = useDaemon();
  const [route, setRoute] = useState<Route>({ view: "fleet" });
  const [overlay, setOverlay] = useState<Overlay>(null);
  const [skipped, setSkipped] = useState(() => localStorage.getItem(SKIPPED_IMPORT) === "1");

  // The tray's "Add a machine…" and "Resolve conflict…" open the window here.
  const model = daemon.state === "up" ? daemon.model : null;
  useEffect(() => {
    if (!window.__TAURI_INTERNALS__) return;
    let off: (() => void) | undefined;
    import("@tauri-apps/api/event").then(({ listen }) =>
      listen<string>("navigate", (e) => {
        if (e.payload === "add-machine") setOverlay({ kind: "add-machine" });
        if (e.payload === "conflict") setOverlay((o) => (model?.conflicts?.[0] ? { kind: "conflict", ref: model.conflicts[0] } : o));
      }).then((u) => (off = u)),
    );
    return () => off?.();
  }, [model]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOverlay(null);
      if ((e.metaKey || e.ctrlKey) && e.key === "n") setOverlay({ kind: "add-machine" });
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  if (daemon.state === "loading") return <div className="window" />;
  if (daemon.state === "down") return <NotRunning />;

  const { status } = daemon;
  const m = daemon.model;
  const projects = m.projects ?? [];
  const firstRun = m.built && projects.length === 0 && !m.teams?.length && !skipped;

  if (firstRun || overlay?.kind === "import") {
    return (
      <Onboarding
        relay={status.relay}
        onDone={() => {
          localStorage.setItem(SKIPPED_IMPORT, "1");
          setSkipped(true);
          setOverlay(null);
          refresh();
        }}
        onJoin={() => {
          localStorage.setItem(SKIPPED_IMPORT, "1");
          setSkipped(true);
          setRoute({ view: "team" });
          setOverlay({ kind: "join" });
        }}
      />
    );
  }

  const project = route.view === "project" ? projects.find((p) => p.id === route.id) : undefined;

  return (
    <div className="window">
      <div className="titlebar" data-tauri-drag-region />
      <div className="body">
        <Sidebar model={m} route={route} go={setRoute} offline={!!status.offline} live={status.live} onImport={() => setOverlay({ kind: "import" })} />
        <main className="main">
          {route.view === "fleet" && (
            <Fleet status={status} model={m} go={setRoute} open={setOverlay} refresh={refresh} />
          )}
          {route.view === "activity" && <ActivityView status={status} model={m} />}
          {route.view === "team" && <TeamView model={m} id={route.id} go={setRoute} open={setOverlay} refresh={refresh} />}
          {route.view === "settings" && <SettingsView go={setRoute} />}
          {route.view === "agents" && <AgentsView model={m} status={status} newSession={() => setOverlay({ kind: "new-session" })} />}
          {route.view === "project" &&
            (project ? (
              <ProjectView project={project} model={m} status={status} go={setRoute} open={setOverlay} refresh={refresh} />
            ) : (
              <Fleet status={status} model={m} go={setRoute} open={setOverlay} refresh={refresh} />
            ))}
        </main>
      </div>
      {overlay?.kind === "add-machine" && (
        <AddMachine
          model={m}
          relay={status.relay}
          close={() => {
            setOverlay(null);
            refresh();
          }}
        />
      )}
      {overlay?.kind === "remove" && (
        <RemoveMachine
          machine={overlay.machine}
          close={() => {
            setOverlay(null);
            refresh();
          }}
        />
      )}
      {overlay?.kind === "machine" && (
        <MachineDialog
          machine={m.machines?.find((x) => x.id === overlay.machine.id) ?? overlay.machine}
          model={m}
          status={status}
          close={() => {
            setOverlay(null);
            refresh();
          }}
          remove={() => setOverlay({ kind: "remove", machine: overlay.machine })}
        />
      )}
      {overlay?.kind === "delete-project" && (
        <DeleteProject
          project={overlay.project}
          close={() => setOverlay(null)}
          deleted={() => {
            setOverlay(null);
            setRoute({ view: "fleet" });
            refresh();
          }}
        />
      )}
      {(overlay?.kind === "new-team" || overlay?.kind === "join" || overlay?.kind.startsWith("team-")) && (
        <TeamDialogs
          key={JSON.stringify(overlay)}
          overlay={overlay as TeamOverlay}
          model={m}
          status={status}
          go={setRoute}
          open={setOverlay}
          close={() => {
            setOverlay(null);
            refresh();
          }}
          refresh={refresh}
        />
      )}
      {overlay?.kind === "new-session" && <NewSession model={m} status={status} close={() => setOverlay(null)} />}
      {overlay?.kind === "conflict" && (
        <ConflictDialog
          conflict={overlay.ref}
          close={() => {
            setOverlay(null);
            refresh();
          }}
        />
      )}
    </div>
  );
}

function projectTone(p: Project, me: string, conflicts: ConflictRef[]) {
  if (conflicts.some((c) => c.project === p.id)) return "danger" as const;
  if (Object.entries(p.sync).some(([id, c]) => id !== me && c.state === "behind")) return "warn" as const;
  return "ok" as const;
}

function Sidebar({
  model,
  route,
  go,
  offline,
  live,
  onImport,
}: {
  onImport: () => void;
  model: Model;
  route: Route;
  go: (r: Route) => void;
  offline: boolean;
  live: boolean;
}) {
  const projects = model.projects ?? [];
  const asking = projects.reduce((n, p) => n + (p.team?.manages ? (p.team.requests?.length ?? 0) : 0), 0);
  const appWaiting = useAppUpdate();
  return (
    <aside className="sidebar">
      <div className="workspace">
        <Logo />
        <span className="workspace-name">Personal</span>
        <ChevronsUpDown size={13} color="var(--text-5)" />
      </div>
      <button className={route.view === "fleet" ? "nav nav-active" : "nav"} onClick={() => go({ view: "fleet" })}>
        <Server size={15} />
        Fleet
      </button>
      <button className={route.view === "activity" ? "nav nav-active" : "nav"} onClick={() => go({ view: "activity" })}>
        <ActivityIcon size={15} />
        Activity
      </button>
      <button className={route.view === "agents" ? "nav nav-active" : "nav"} onClick={() => go({ view: "agents" })}>
        <Bot size={15} />
        Agent access
      </button>
      <button className={route.view === "team" ? "nav nav-active" : "nav"} onClick={() => go({ view: "team" })}>
        <Users size={15} />
        Teams
        {asking > 0 && <span className="nav-count">{asking}</span>}
      </button>
      <div className="sidebar-label">
        <span className="p-label">projects</span>
        <button className="icon-button" aria-label="Import env files" title="Import env files from this machine" onClick={onImport}>
          <Plus size={13} />
        </button>
      </div>
      {projects.length === 0 && <div className="nav nav-muted">none yet</div>}
      {projects.map((p) => (
        <button
          key={p.vault_id}
          className={route.view === "project" && route.id === p.id ? "nav nav-project nav-active" : "nav nav-project"}
          onClick={() => go({ view: "project", id: p.id })}
        >
          <StatusSquare tone={projectTone(p, model.me, model.conflicts ?? [])} />
          <span className="nav-project-name">{p.name}</span>
          <span className="p-label">{p.secrets}</span>
        </button>
      ))}
      <div style={{ flex: 1 }} />
      <button className={route.view === "settings" ? "nav nav-active" : "nav"} onClick={() => go({ view: "settings" })}>
        <SettingsIcon size={15} />
        <span className="nav-project-name">Settings</span>
        {appWaiting && (
          <span className="p-label nav-update" title={`Portal ${appWaiting} is ready to install`}>
            update
          </span>
        )}
      </button>
      <div className="p-hairline" />
      <div className="sidebar-status">
        <StatusSquare tone={offline ? "warn" : "ok"} />
        <span className="p-label">{offline ? "relay unreachable · cached" : live ? "end-to-end encrypted · live" : "end-to-end encrypted"}</span>
      </div>
    </aside>
  );
}
