import { Activity as ActivityIcon, Bot, ChevronsUpDown, Plus, Server, Settings as SettingsIcon, Users } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Bone, Logo, PortalLoader, Skeleton, StatusSquare, Waiting, usePending } from "@portal/ui";
import { type ConflictRef, type Machine, type Model, type Project, isBuilt, useAppUpdate, useDaemon } from "./api";
import { RemoveMachine } from "./screens/RemoveMachine";
import { AgentsView } from "./screens/Agents";
import { DeleteProject } from "./screens/DeleteProject";
import { MachineDialog } from "./screens/MachineDialog";
import { NewSession } from "./screens/NewSession";
import { AddMachine } from "./screens/AddMachine";
import { ActivityView } from "./screens/Activity";
import { ConflictDialog } from "./screens/Conflict";
import { Fleet, FleetSkeleton } from "./screens/Fleet";
import { NotRunning } from "./screens/NotRunning";
import { Onboarding } from "./screens/Onboarding";
import { ProjectView } from "./screens/Project";
import { SettingsView } from "./screens/Settings";
import { TeamView } from "./screens/Team";
import { updateMark } from "./updates";
import { TeamDialogs, type TeamOverlay } from "./screens/TeamDialogs";

export type Route =
  | { view: "fleet" }
  | { view: "activity" }
  | { view: "agents" }
  | { view: "team"; id?: string }
  | { view: "settings"; at?: "updates" }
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

  // The tray's "Add a machine…", "Resolve conflict…" and "Update to …" open the window here.
  // One listener for good: registering it again on each change could miss a click.
  const conflict = useRef<ConflictRef | undefined>(undefined);
  conflict.current = daemon.state === "up" ? daemon.model.conflicts?.[0] : undefined;
  useEffect(() => {
    if (!window.__TAURI_INTERNALS__) return;
    let off: (() => void) | undefined;
    import("@tauri-apps/api/event").then(({ listen }) =>
      listen<string>("navigate", (e) => {
        if (e.payload === "add-machine") setOverlay({ kind: "add-machine" });
        if (e.payload === "updates") setRoute({ view: "settings", at: "updates" });
        if (e.payload === "conflict") setOverlay((o) => (conflict.current ? { kind: "conflict", ref: conflict.current } : o));
      }).then((u) => (off = u)),
    );
    return () => off?.();
  }, []);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOverlay(null);
      if ((e.metaKey || e.ctrlKey) && e.key === "n") setOverlay({ kind: "add-machine" });
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // A daemon that just started has no model until its first sync is through.
  // (If it can't sync, that's as much as there is: the sidebar says why.)
  const unbuilt = daemon.state === "up" && !isBuilt(daemon.model) && !daemon.status.offline;
  // Until then it isn't known whether onboarding comes next, so the whole window waits.
  const opening = usePending(daemon.state === "loading" || (unbuilt && !skipped));
  const first = usePending(unbuilt);

  if (daemon.state === "down") return <NotRunning />;
  if (daemon.state === "loading" || opening.on) {
    return (
      <div className="window">
        <div className="titlebar" data-tauri-drag-region />
        {opening.shown && <PortalLoader center label={daemon.state === "loading" ? "opening Portal…" : "syncing this machine for the first time…"} />}
      </div>
    );
  }

  const { status } = daemon;
  const m = daemon.model;
  const projects = m.projects ?? [];
  const firstRun = isBuilt(m) && projects.length === 0 && !m.teams?.length && !skipped;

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
        synced={refresh}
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
        <Sidebar
          model={m}
          route={route}
          go={setRoute}
          offline={!!status.offline}
          live={status.live}
          reconnecting={!!daemon.reconnecting}
          loading={first}
          onImport={() => setOverlay({ kind: "import" })}
        />
        <main className="main">
          {first.on && route.view === "fleet" && <FleetSkeleton shown={first.shown} />}
          {first.on && (route.view === "activity" || route.view === "team") && first.shown && <PortalLoader center label="syncing this machine…" />}
          {!first.on && route.view === "fleet" && (
            <Fleet status={status} model={m} go={setRoute} open={setOverlay} refresh={refresh} />
          )}
          {!first.on && route.view === "activity" && <ActivityView status={status} model={m} />}
          {!first.on && route.view === "team" && <TeamView model={m} id={route.id} go={setRoute} open={setOverlay} refresh={refresh} />}
          {route.view === "settings" && <SettingsView route={route} go={setRoute} />}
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
          deleted={async () => {
            await refresh(); // the list is right before the dialog goes
            setOverlay(null);
            setRoute({ view: "fleet" });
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
          settled={refresh}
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
  reconnecting,
  loading,
  onImport,
}: {
  /** The daemon stopped answering a moment ago. */
  reconnecting: boolean;
  /** No model yet: the project list is on its way. */
  loading: { on: boolean; shown: boolean };
  onImport: () => void;
  model: Model;
  route: Route;
  go: (r: Route) => void;
  offline: boolean;
  live: boolean;
}) {
  const projects = model.projects ?? [];
  const asking = projects.reduce((n, p) => n + (p.team?.manages ? (p.team.requests?.length ?? 0) : 0), 0);
  const mark = updateMark(useAppUpdate());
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
      {loading.on ? (
        <Skeleton label="Loading projects" shown={loading.shown}>
          {[92, 116, 76].map((w, i) => (
            <div key={w} className="nav nav-project nav-bone">
              <Bone w={8} at={i} />
              <span style={{ flex: 1 }}>
                <Bone w={w} at={i + 1} />
              </span>
              <Bone w={8} at={i + 3} />
            </div>
          ))}
        </Skeleton>
      ) : (
        projects.length === 0 && <div className="nav nav-muted">none yet</div>
      )}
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
      <button className={route.view === "settings" ? "nav nav-active" : "nav"} onClick={() => go({ view: "settings", at: mark ? "updates" : undefined })}>
        <SettingsIcon size={15} />
        <span className="nav-project-name">Settings</span>
        {mark && (
          <span className="p-label nav-update" title={mark.title}>
            {mark.text}
          </span>
        )}
      </button>
      <div className="p-hairline" />
      <div className="sidebar-status">
        {reconnecting ? (
          <Waiting label="reconnecting to Portal…" />
        ) : (
          <>
            <StatusSquare tone={offline ? "warn" : "ok"} />
            <span className="p-label">{offline ? "relay unreachable · cached" : live ? "end-to-end encrypted · live" : "end-to-end encrypted"}</span>
          </>
        )}
      </div>
    </aside>
  );
}
