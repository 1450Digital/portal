// The daemon's LocalAPI, typed. Mirrors internal/daemon (model.go, actions.go)
// and engine (FileStatus, ConflictView). Key names and masked values only.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import type { AppUpdate } from "./updates";

export type FileState = "synced" | "modified" | "behind" | "diverged" | "conflict" | "not pulled" | "missing";

export interface FileStatus {
  path: string;
  state: FileState;
  local: number;
  remote: number;
  local_version: number;
  remote_version: number;
  by: string;
  keys?: string[];
  held?: boolean; // the conflicting keys keep this machine's value; the rest syncs
  unsent?: boolean; // local edits not on the relay yet
  kept?: string[]; // keys this machine keeps its own values for
}

export interface Checkout {
  root: string;
  project: string;
  files: FileStatus[] | null;
  warnings?: string[];
  sends: boolean; // false: edits stay here until `portal push` (follower, or a filled checkout)
  error?: string;
  /** On a project with environments: the one this checkout has, and why ("branch main", "pinned"). */
  env?: string;
  env_why?: string;
  /** The environment its branch maps to, when this machine can't read it. */
  env_wanted?: string;
  /** Why it hasn't switched to the environment it should have yet. */
  env_held?: string;
  env_switched?: string;
  branch?: string;
  /** Keeps env whatever its branch (`portal env use`). */
  env_pinned?: boolean;
  mirrors?: MirrorStatus[];
}

export interface ActivityItem {
  at: string;
  root: string;
  path: string;
  action: string;
  detail?: string;
}

export interface Status {
  pid: number;
  started: string;
  machine: string;
  account: string;
  relay: string;
  mode: string;
  role: "source" | "follower";
  exe: string; // the portal binary the daemon runs
  offline?: string;
  live: boolean;
  last_sync: string;
  checkouts: Checkout[] | null;
  activity: ActivityItem[] | null;
}

export interface Machine {
  id: string;
  name: string;
  self: boolean;
  kit?: boolean;
  last_seen?: string;
  /** Gets every new project, rather than only those it's given. */
  new_projects?: boolean;
  /** The Portal version its newest receipt reports. */
  version?: string;
  /** It reports none: Portal from before environments (alpha.6 or earlier). */
  older?: boolean;
}

export interface Cell {
  state: "synced" | "behind" | "conflict" | "none";
  behind?: number;
}

export interface KeyInfo {
  key: string;
  masked: string;
  at: string;
  by: string;
  kept_by?: string[]; // machines that keep their own value for this key
}

export interface ProjectFile {
  path: string;
  version: number;
  by: string;
  at: string;
  keys?: KeyInfo[] | null;
}

export interface FileChange {
  seq: number;
  path: string;
  op: "put" | "delete";
  by: string;
  at: string;
  added?: string[];
  changed?: string[];
  removed?: string[];
  machine?: string; // set: a change to this machine's own values (added = started keeping, removed = gave back)
  /** Set: a change to who does what in the project (path is empty). */
  policy?: PolicyChange;
  project: string;
  vault_id: string;
  /** The environment changed, other than development. */
  env?: string;
}

/** One version of a project's rules, by machine name. */
export interface PolicyChange {
  followers?: string[];
  sources?: string[];
  settlers?: string[];
  settlers_changed?: boolean;
  /** Written by a follower without the right to: it changed nothing. */
  ignored?: boolean;
}

/** Who does what in a project, by machine ID (SYNC-RULES §4.8). */
export interface ProjectPolicy {
  followers: string[];
  /** Empty: every machine that isn't a follower. */
  settlers: string[];
  /** This machine may change it. */
  admin: boolean;
  set_by?: string;
  set_at?: string;
  ignored?: number;
}

/** Something a sync, keep, resolve or undo did. */
export interface Change {
  path: string;
  action: string;
  detail?: string;
  keys?: string[];
}

export type Side = "mine" | "theirs" | "own";

export type Role = "owner" | "admin" | "writer" | "reader";

/** Another account a project is shared with (SYNC-RULES §4, T1). */
export interface Member {
  account: string;
  name: string;
  role: Exclude<Role, "owner">;
  /** A team-owned machine (a CI runner, an agent box): a reader that only injects. */
  service?: boolean;
  /** The environments it's limited to (empty: every open one): a service
   *  machine's, or a person's whose teams reach only some. */
  envs?: string[];
}

/** A team a project is given to (SYNC-RULES §4.11). */
export interface GivenTeam {
  id: string;
  name: string;
  role: "writer" | "reader";
  /** The environments it reads, development first. */
  reads: string[];
  /** That's every open one, those added later included. */
  all: boolean;
}

/** How someone is in a project: by name, through teams, or kept out. */
export interface Through {
  account: string;
  name: string;
  /** The role given by name, if any. */
  direct?: Member["role"];
  teams: { id: string; name: string }[];
  /** Taken out by hand, and kept out until let back in. */
  out?: boolean;
}

/** A project a team has, and what isn't done yet. People by name. */
export interface TeamReach {
  vault_id: string;
  project: string;
  owner: string;
  role?: "writer" | "reader";
  reads: string[];
  all: boolean;
  /** This machine may change what the team has of it. */
  runs: boolean;
  joining?: string[];
  leaving?: string[];
  kept_out?: string[];
  rekeying?: boolean;
  /** This machine can't read it (yet). */
  unread?: boolean;
  error?: string;
  waiting?: string;
  /** Machines that run it on a Portal from before teams. */
  older?: string[];
  /** What's left to do, in a sentence. */
  undone?: string;
}

/** A team: people who are given projects together. */
export interface Team {
  id: string;
  name: string;
  owner: string;
  owner_name: string;
  me: string;
  role: "owner" | "admin" | "member";
  /** This machine may change its people, name and projects. */
  runs: boolean;
  mine: boolean;
  /** Deleted, with projects still to leave it. */
  deleted?: boolean;
  people: { account: string; name: string; role: "owner" | "admin" | "member" }[];
  projects: TeamReach[];
  error?: string;
  invite?: TeamInvite;
}

export type TeamChange =
  | { action: "create"; name: string; as: string }
  | { action: "rename"; team: string; name: string }
  | { action: "delete"; team: string }
  | { action: "remove"; team: string; member: string }
  | { action: "role"; team: string; member: string; role: "admin" | "member" }
  | { action: "give"; team: string; vault_id: string; role: GivenTeam["role"]; limited: boolean; envs?: string[] }
  | { action: "take"; team: string; vault_id: string }
  | { action: "let-in"; vault_id: string; member: string };

/** What a change to a team did. */
export interface TeamChanged {
  team: string;
  /** Per project, keys people could read until now and no longer do. */
  exposed?: Record<string, string[]>;
  rotated?: string[];
  pending?: { project: string; why: string }[];
}

/** An invite someone typed the code of, before they answer it. */
export interface JoinOffer {
  id: string;
  from: string;
  owner_name?: string;
  team?: string;
  project?: string;
  role?: Member["role"];
  projects?: { project: string; role: string; envs?: string[] }[];
  more?: number;
}

/** A key a teammate changed while this account (unshared) or one of its machines (kept) had its own value. */
export interface TeamClash {
  path: string;
  /** "" for a whole file. */
  key: string;
  /** "Sara · sara-mbp" */
  by: string;
  /** The machine that keeps its own value; absent for this account's unshared value. */
  machine?: string;
  machine_name?: string;
}

/** Someone asking for the project (`portal team ask`). */
export interface TeamRequest {
  account: string;
  name: string;
  at: string;
}

/** An invite started from the app. */
export interface TeamInvite {
  code: string;
  relay: string;
  role: Member["role"];
  service?: boolean;
  state: "waiting" | "joined" | "failed";
  member?: string;
  error?: string;
  expires: string;
}

/** Who a project is shared with, and what this account hasn't shared. */
export interface ProjectTeam {
  owner: string;
  owner_name: string;
  /** This account owns it. */
  mine: boolean;
  role: Role;
  /** This account runs the team: owner or admin. */
  manages: boolean;
  /** This account's ID. */
  me: string;
  members: Member[];
  /** Per file, keys this account's copy has that the team's doesn't ("" = whole file). */
  unshared?: Record<string, string[]>;
  clashes?: TeamClash[];
  requests?: TeamRequest[];
  invite?: TeamInvite;
  /** The teams it's given to, and the people who came with them. */
  teams?: GivenTeam[];
  through?: Through[];
  /** Machines that run it on a Portal from before teams, when a team has it. */
  older?: string[];
}

/** A branch rule: checkouts on a matching branch get env. */
export interface BranchRule {
  pattern: string;
  env: string;
}

/** One environment of a project (SYNC-RULES §4.10). */
export interface EnvView {
  name: string;
  vault_id: string;
  from?: string;
  restricted?: boolean;
  /** Why this machine can't read it: "not let in" or "not on this machine". */
  locked?: string;
  /** Keys still with the values they were copied with from `from`. Names only. */
  copied?: string[];
  /** For a restricted environment of a shared project: who reads it, the owner first. */
  readers?: (Omit<Member, "role"> & { role: Role })[];
  /** The environment as the project page shows it; absent for development and when locked. */
  view?: Project;
}

export interface ProjectEnvs {
  /** Development first. */
  list: EnvView[];
  branches: BranchRule[];
  /** This machine may map branches, restrict, grant and revoke. */
  runs: boolean;
  /** This machine may add and remove environments (the owner's). */
  adds: boolean;
  default_branch?: string;
  /** The project's machines on Portal from before environments, by name. */
  older?: string[];
  mirrors: Mirror[];
}

export const DEV = "development";

/** The environment a checkout has. */
export function envOf(c: Checkout): string {
  return c.env || DEV;
}

/** Production-like environments are shown in the warning colour everywhere. */
export function envTone(name: string, restricted?: boolean): "warn" | "neutral" {
  return name === "production" || name === "prod" || name === "live" || restricted ? "warn" : "neutral";
}

export interface Project {
  id: string;
  name: string;
  vault_id: string;
  files: ProjectFile[] | null;
  secrets: number;
  sync: Record<string, Cell>;
  checkouts: Checkout[] | null;
  history: FileChange[] | null;
  /** Machines that can read it. */
  access?: string[] | null;
  policy?: ProjectPolicy;
  team?: ProjectTeam;
  /** The project's environments (not on an environment's own view). */
  envs?: ProjectEnvs;
}

export interface ConflictRef {
  root: string;
  path: string;
  project: string;
  keys: string[] | null;
}

export interface Model {
  built: string;
  me: string;
  machines: Machine[] | null;
  projects: Project[] | null;
  conflicts: ConflictRef[] | null;
  history: FileChange[] | null;
  /** The teams this account is in. */
  teams?: Team[] | null;
  /** What this person is called on this machine (git's user.name). */
  person?: string;
}

export interface ConflictView {
  root: string;
  path: string;
  project: string;
  me: string;
  them: string;
  them_at: string;
  base_at: string;
  /** them: who gave the key its shared value, and when. */
  keys: { key: string; base: string; mine: string; theirs: string; them?: string; them_at?: string; host_like?: boolean }[] | null;
  merged: { key: string; how: "added" | "changed" | "removed"; from: string }[] | null;
  unchanged: number;
  held?: boolean; // can be settled by each machine keeping its own value
  /** This machine may settle with its own value. */
  settles?: boolean;
}

export interface PairingRequest {
  id: string;
  name: string;
  hostname: string;
  os: string;
  arch: string;
  mode: "files" | "inject";
  address: string;
}

export interface PairingResult {
  approved: boolean;
  machine?: string;
  projects?: number;
  error?: string;
}

export interface RevokeResult {
  name: string;
  rotated: string[] | null;
  exposed: Record<string, string[]> | null;
}

export interface ImportCandidate {
  root: string;
  path: string;
  project: string;
  vars: number;
  ignored: boolean;
  known: boolean;
}

/** One agent session on this machine (`portal session`). Names only. */
export interface AgentSession {
  id: string;
  name: string;
  project: string;
  vault_id: string;
  files: string[] | null;
  keys: string[] | null; // empty: every key in its files
  reveal: string[] | null; // keys it may read
  state: "active" | "expired" | "revoked";
  created: string;
  expires: string;
  last?: string;
  uses: number;
  refused: number;
}

/** One line of the agent access log. Never a value. */
export interface AgentEvent {
  at: string;
  session?: string;
  action: "created" | "revoked" | "list" | "run" | "reveal" | "refused";
  keys?: string[] | null;
  detail?: string;
}

export interface AgentSessions {
  sessions: AgentSession[];
  log: AgentEvent[]; // newest first
}

export type EnvRequest =
  | { vault_id: string; action: "add"; env: string; from?: string; empty?: boolean; restricted?: boolean; map?: string }
  | { vault_id: string; action: "remove" | "restrict" | "open"; env: string }
  | { vault_id: string; action: "map"; pattern: string; env: string }
  | { vault_id: string; action: "unmap"; pattern: string }
  | { vault_id: string; action: "grant"; env: string; member: string; role?: Member["role"] }
  | { vault_id: string; action: "revoke"; env: string; member: string }
  | { vault_id: string; action: "use"; root: string; env: string }
  | { vault_id: string; action: "mirror"; from: string; to: string; keys?: string[] }
  | { vault_id: string; action: "unmirror"; to: string };

/** A file every checkout also writes at another path, only Keys if set. */
export interface Mirror {
  from: string;
  to: string;
  keys?: string[];
}

/** How a mirror stands in one checkout. */
export interface MirrorStatus extends Mirror {
  state: "written" | "edited" | "exists" | "tracked" | "no-source" | "inject" | "pending";
}

/** What the Settings screen shows (GET /v1/settings). Names, IDs and versions only. */
export interface Settings {
  machine: {
    id: string;
    name: string;
    mode: "files" | "inject";
    /** For projects whose rules don't name it. */
    role: "source" | "follower";
    /** Projects where it follows now. */
    follows: string[];
    projects: number;
    new_projects: boolean;
    keystore: string;
  };
  account: { id: string; relay: string; live: boolean; offline?: string; machines: number; recovery_kit?: string };
  update: SettingsUpdate;
  service: { service: boolean; pid: number; started: string; exe: string; hook_seen?: string };
  roots: string[];
  home: string;
}

export interface SettingsUpdate {
  version: string;
  latest?: string;
  newer?: boolean;
  checked?: string;
  error?: string;
  auto: boolean;
  /** Who updates it when the daemon can't: the app, a dev build, a package manager, or a daemon not run as a service. */
  managed?: "app" | "dev" | "readonly" | "foreground";
}

/** Thrown when no daemon is listening. */
export class NotRunning extends Error {}

type Transport = (method: "GET" | "POST", path: string, body?: unknown) => Promise<unknown>;

declare global {
  interface Window {
    __TAURI_INTERNALS__?: unknown;
  }
}

// In the app: a Tauri command over the daemon's unix socket. In a plain
// browser (vite dev): the dev server's /localapi proxy to the same socket.
const tauri: Transport = async (method, path, body) => {
  const { invoke } = await import("@tauri-apps/api/core");
  try {
    return await invoke("daemon", { method, path, body: body === undefined ? null : JSON.stringify(body) });
  } catch (e) {
    const msg = String(e);
    if (msg === "daemon not running") throw new NotRunning(msg);
    throw new Error(msg);
  }
};

const proxy: Transport = async (method, path, body) => {
  const res = await fetch(`/localapi${path}`, {
    method,
    headers: { "Portal-Client": "desktop", "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 502) throw new NotRunning("daemon not running");
  const text = await res.text();
  const json = text ? JSON.parse(text) : null;
  if (!res.ok) throw new Error(json?.error ?? text);
  return json;
};

const transport: Transport = typeof window !== "undefined" && window.__TAURI_INTERNALS__ ? tauri : proxy;

export const api = {
  status: () => transport("GET", "/v1/status") as Promise<Status>,
  model: () => transport("GET", "/v1/model") as Promise<Model>,
  sync: () => transport("POST", "/v1/sync"),
  conflict: (root: string, path: string) =>
    transport("GET", `/v1/conflict?root=${encodeURIComponent(root)}&path=${encodeURIComponent(path)}`) as Promise<ConflictView>,
  resolve: (r: { root: string; path: string; side?: Side; keep?: Record<string, Side> }) => transport("POST", "/v1/resolve", r),
  /** Keeps keys at this machine's own value in a checkout, or gives them back to the shared value. */
  keep: (root: string, path: string, keys: string[], keep: boolean) =>
    transport("POST", "/v1/keep", { root, path, keys, keep }) as Promise<Change>,
  /** Takes back one version of a file, keeping later changes. */
  undo: (vault_id: string, seq: number) => transport("POST", "/v1/undo", { vault_id, seq }) as Promise<Change>,
  share: (vault_id: string, keys?: string[], settle?: { mine?: string[]; theirs?: string[] }) =>
    transport("POST", "/v1/share", { vault_id, keys, ...settle }) as Promise<Change[]>,
  /** Starts an invite; the code is in the result, and the project's team.invite follows it. */
  /** envs: for a service machine, the environments it reads (empty: every open one). */
  invite: (vault_id: string, role: Member["role"], service = false, envs?: string[]) =>
    transport("POST", "/v1/invite", { vault_id, role, service, envs }) as Promise<TeamInvite>,
  cancelInvite: (vault_id: string) => transport("POST", "/v1/invite/cancel", { vault_id }) as Promise<object>,
  /** Lets someone asking for the project in, or says not now. */
  answer: (vault_id: string, account: string, answer: { role: Member["role"] } | { decline: true }) =>
    transport("POST", "/v1/answer", { vault_id, account, ...answer }) as Promise<Member>,
  setMember: (vault_id: string, member: string, change: { role?: Member["role"]; remove?: boolean }) =>
    transport("POST", "/v1/member", { vault_id, member, ...change }) as Promise<{ member: Member; readable?: string[] }>,
  /** Changes a team, or what a project gives one (SYNC-RULES §4.11). */
  team: (c: TeamChange) => transport("POST", "/v1/teams", c) as Promise<TeamChanged>,
  /** Answers an invite code, to a project or a team, and shows what it's for. Nothing is joined until decideJoin. */
  beginJoin: (code: string, name: string) => transport("POST", "/v1/joins", { code, name }) as Promise<JoinOffer>,
  decideJoin: (id: string, accept: boolean) => transport("POST", `/v1/joins/${id}`, { accept }),
  beginPairing: (code: string) => transport("POST", "/v1/pairings", { code }) as Promise<PairingRequest>,
  decidePairing: (id: string, d: { approve: boolean; vaults?: string[] | null; mode?: string }) =>
    transport("POST", `/v1/pairings/${id}`, d) as Promise<PairingResult>,
  revoke: (id: string) => transport("POST", `/v1/devices/${encodeURIComponent(id)}/revoke`) as Promise<RevokeResult>,
  scanImports: () => transport("GET", "/v1/import") as Promise<{ files: ImportCandidate[] | null; roots: string[] | null; home: string }>,
  import: (files: { root: string; path: string }[]) => transport("POST", "/v1/import", { files }),
  /** Gives a machine a project, or takes it away (the project's key changes). */
  setAccess: (vault_id: string, device: string, give: boolean) => transport("POST", "/v1/access", { vault_id, device, give }),
  setFollower: (vault_id: string, device: string, follower: boolean) => transport("POST", "/v1/policy", { vault_id, device, follower }),
  setSettlers: (vault_id: string, settlers: string[]) => transport("POST", "/v1/policy", { vault_id, settlers }),
  setNewProjects: (device: string, on: boolean) =>
    transport("POST", `/v1/devices/${encodeURIComponent(device)}/new-projects`, { on }),
  /** Changes a project's environments; vault_id is the project's (development's). */
  envs: (r: EnvRequest) => transport("POST", "/v1/envs", r) as Promise<{ member?: Member; readable?: string[] }>,
  settings: () => transport("GET", "/v1/settings") as Promise<Settings>,
  changeSettings: (c: { auto_update?: boolean; role?: "source" | "follower" }) => transport("POST", "/v1/settings", c),
  /** Checks for the newest release; with install, installs it and restarts the daemon. */
  checkUpdate: (install = false) => transport("POST", "/v1/update", { install }) as Promise<SettingsUpdate>,
  removeRoot: (path: string) => transport("POST", "/v1/roots/remove", { path }),
  deleteProject: (vault_id: string) => transport("POST", `/v1/projects/${encodeURIComponent(vault_id)}/delete`),
  sessions: () => transport("GET", "/v1/sessions") as Promise<AgentSessions>,
  newSession: (r: { name: string; vault_id: string; keys?: string[]; reveal?: string[]; ttl?: string }) =>
    transport("POST", "/v1/sessions", r) as Promise<{ session: AgentSession; token: string }>,
  revokeSession: (id: string) => transport("POST", `/v1/sessions/${encodeURIComponent(id)}/revoke`),
  /** Adds a folder to scan (and to watch for new clones), then rescans. */
  addRoot: (path: string) =>
    transport("POST", "/v1/roots", { path }) as Promise<{ files: ImportCandidate[] | null; roots: string[] | null; home: string }>,
};

/** What the app knows about setting this machine up (the app only). */
export interface Setup {
  bundled: boolean; // the app carries the portal CLI
  command: string; // how to type it in a terminal
  logged_in: boolean;
}

const inApp = typeof window !== "undefined" && !!window.__TAURI_INTERNALS__;

/** Null outside the app (vite dev in a browser). */
export async function setup(): Promise<Setup | null> {
  if (!inApp) return null;
  const { invoke } = await import("@tauri-apps/api/core");
  return (await invoke("setup")) as Setup | null;
}

/** What `portal login`, `join` and `recovery-kit new` answer with --json. */
export interface SetUp {
  machine: string;
  account: string;
  relay: string;
  kit?: string; // the recovery kit as printed: shown once
  kit_error?: string; // the account is made, but has no kit yet
}

async function call<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
  const { invoke } = await import("@tauri-apps/api/core");
  return (await invoke(cmd, args)) as T;
}

// First-time setup, run by the CLI inside the app (the app only).
export const firstRun = {
  createAccount: (relay: string, token: string, name: string) => call<SetUp>("create_account", { relay, token, name }),
  newKit: () => call<SetUp>("new_kit"),
  /** The code to enter on a machine that's on the account. */
  join: async (relay: string, name: string) => (await call<{ code: string }>("join_start", { relay, name })).code,
  /** Resolves once that machine approved this one. */
  joined: () => call<SetUp & { approver: string; projects: number }>("join_wait"),
  cancelJoin: () => call<null>("join_cancel"),
};

/** The native folder picker (the app only); null if cancelled or in a browser. */
export async function pickFolder(): Promise<string | null> {
  if (!inApp) return null;
  const { invoke } = await import("@tauri-apps/api/core");
  return (await invoke("pick_folder")) as string | null;
}

// The app updater's state: one copy for every screen. The app sends each
// change as it happens, so a release shows everywhere the moment it's found.
let appUpdate: AppUpdate | null = null;
const updateWatchers = new Set<() => void>();
let watchingUpdates = false;

function setAppUpdate(u: AppUpdate) {
  if (appUpdate && u.rev < appUpdate.rev) return;
  appUpdate = u;
  updateWatchers.forEach((f) => f());
}

async function startWatchingUpdates() {
  if (!inApp || watchingUpdates) return;
  watchingUpdates = true;
  const { listen } = await import("@tauri-apps/api/event");
  await listen<AppUpdate>("app-update", (e) => setAppUpdate(e.payload));
  const { invoke } = await import("@tauri-apps/api/core");
  setAppUpdate((await invoke("app_update")) as AppUpdate);
}

function watchAppUpdate(f: () => void) {
  updateWatchers.add(f);
  startWatchingUpdates().catch(() => (watchingUpdates = false));
  return () => {
    updateWatchers.delete(f);
  };
}

/** Updates of the app itself, as they happen; null outside the app. */
export function useAppUpdate(): AppUpdate | null {
  return useSyncExternalStore(watchAppUpdate, () => appUpdate);
}

/** Has the app look for its newest release now. Why that failed is in its state. */
export async function checkAppUpdate(): Promise<void> {
  const { invoke } = await import("@tauri-apps/api/core");
  setAppUpdate((await invoke("check_app_update")) as AppUpdate);
}

/** Installs the app's newest release; the app relaunches when it's done. Why that failed is in its state. */
export async function installAppUpdate(): Promise<void> {
  const { invoke } = await import("@tauri-apps/api/core");
  await invoke("install_app_update").catch(() => {});
}

/** Installs and starts the daemon service with the CLI inside the app. */
export async function startDaemon(): Promise<void> {
  const { invoke } = await import("@tauri-apps/api/core");
  await invoke("start_daemon");
}

export type Daemon =
  | { state: "loading" }
  | { state: "down" }
  /** reconnecting: it stopped answering a moment ago, and this is the last it said. */
  | { state: "up"; status: Status; model: Model; error?: string; reconnecting?: boolean };

/** The daemon has no model until its first sync after it starts. */
export function isBuilt(m: Model): boolean {
  return !!m.built && !m.built.startsWith("0001");
}

/** How long a daemon that stopped answering may take to come back (an update
 *  or a restart takes seconds) before the window says it isn't running. */
const RECONNECT_FOR = 10_000;

/** How long refresh() waits for the sync it asked for. */
const SYNC_WAIT = 15_000;

/**
 * Polls the daemon. refresh() asks for a sync, and resolves once what's on
 * screen includes it, so a control can stay busy until its change shows.
 */
export function useDaemon(every = 2000): [Daemon, () => Promise<void>] {
  const [d, setD] = useState<Daemon>({ state: "loading" });
  const tick = useRef<() => void>(() => {});
  const waiting = useRef(new Set<{ since: number; done: () => void }>());
  useEffect(() => {
    let alive = true;
    let timer: ReturnType<typeof setTimeout>;
    let last: Extract<Daemon, { state: "up" }> | null = null;
    let lostAt = 0;
    const poll = async () => {
      clearTimeout(timer);
      try {
        const [status, model] = await Promise.all([api.status(), api.model()]);
        if (!alive) return;
        lostAt = 0;
        // A daemon that just restarted has nothing yet: keep what's on screen.
        const keep = last && !isBuilt(model) && !status.offline ? last.model : model;
        last = { state: "up", status, model: keep };
        setD(last);
        for (const w of waiting.current) {
          const synced = status.offline ? status.last_sync : model.built;
          if (new Date(synced).getTime() >= w.since) w.done();
        }
      } catch (e) {
        if (!alive) return;
        if (!(e instanceof NotRunning)) {
          setD((prev) => (prev.state === "up" ? { ...prev, error: String(e) } : { state: "down" }));
        } else if (last && Date.now() - (lostAt ||= Date.now()) < RECONNECT_FOR) {
          setD({ ...last, reconnecting: true });
        } else {
          last = null;
          setD({ state: "down" });
        }
      }
      clearTimeout(timer);
      timer = setTimeout(poll, lostAt || waiting.current.size ? Math.min(500, every) : every);
    };
    tick.current = poll;
    poll();
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [every]);
  const refresh = useCallback(
    () =>
      new Promise<void>((resolve) => {
        const w = {
          since: Date.now(),
          done: () => {
            clearTimeout(limit);
            waiting.current.delete(w);
            resolve();
          },
        };
        const limit = setTimeout(w.done, SYNC_WAIT);
        waiting.current.add(w);
        api.sync().catch(w.done);
        setTimeout(() => tick.current(), 250);
      }),
    [],
  );
  return [d, refresh];
}

// ---- display helpers ----

export function ago(t?: string): string {
  if (!t || t.startsWith("0001")) return "never";
  const s = Math.max(0, Math.round((Date.now() - new Date(t).getTime()) / 1000));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}

export function clock(t: string): string {
  const d = new Date(t);
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

/** ~/code/x for paths under the user's home. */
export function tilde(p: string, home?: string): string {
  const h = home ?? guessHome(p);
  return h && p.startsWith(h + "/") ? "~" + p.slice(h.length) : p;
}

/** A path short enough for a side column: the tail matters most. */
export function shortPath(p: string, max = 34, home?: string): string {
  const t = tilde(p, home);
  if (t.length <= max) return t;
  const parts = t.split("/");
  let out = parts.pop() ?? "";
  while (parts.length && out.length + parts[parts.length - 1].length + 1 <= max - 2) out = parts.pop() + "/" + out;
  return "…/" + out;
}

function guessHome(p: string): string | undefined {
  const m = p.match(/^(\/Users\/[^/]+|\/home\/[^/]+|\/root)/);
  return m?.[1];
}

export function plural(n: number, one: string, many = one + "s"): string {
  return `${n} ${n === 1 ? one : many}`;
}

export function shortProject(id: string): string {
  return id.split("/").pop() || id;
}

/** The keys a change touched, for one-line summaries. */
export function changeKeys(c: FileChange): string[] {
  return [...(c.added ?? []), ...(c.changed ?? []), ...(c.removed ?? [])];
}

/** The machines on the account; the paper recovery kit is not one. */
export function machinesOf(m: Model): Machine[] {
  return (m.machines ?? []).filter((x) => !x.kit);
}

export function hasKit(m: Model): boolean {
  return (m.machines ?? []).some((x) => x.kit);
}

/** A machine is offline if nothing has been heard from it in 10 minutes. */
export function machineOnline(m: Machine): boolean {
  if (m.self) return true;
  if (!m.last_seen || m.last_seen.startsWith("0001")) return false;
  return Date.now() - new Date(m.last_seen).getTime() < 10 * 60 * 1000;
}
