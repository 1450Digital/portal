import { Laptop, Server } from "lucide-react";
import { useState } from "react";
import { Button, StatusSquare, Working } from "@portal/ui";
import { type Machine, type Model, type Project, type Status, ago, api, machineOnline, plural } from "../api";
import { Checkbox, ErrorLine, Esc, Modal, ModalFoot, Segmented } from "./common";

/**
 * One machine: which projects it reads, whether it gets new ones, and in
 * each whether it sends its edits or follows. Taking a project away changes
 * that project's key, so it is asked for in two steps; giving one is
 * immediate. Only a machine that sends in a project can change its rules
 * (SYNC-RULES §4.8): a follower can't make itself a source again.
 */
export function MachineDialog({
  machine: m,
  model,
  status,
  close,
  remove,
}: {
  machine: Machine;
  model: Model;
  status: Status;
  close: () => void;
  remove: () => void;
}) {
  const projects = model.projects ?? [];
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<Project | null>(null);
  // What was asked for, shown until the next model arrives.
  const [pending, setPending] = useState<Record<string, boolean>>({});
  const [news, setNews] = useState<boolean | undefined>(undefined);
  const [roles, setRoles] = useState<Record<string, boolean>>({});
  // Changing the machine's role in several projects goes one by one.
  const [done, setDone] = useState<{ n: number; of: number } | null>(null);

  const reads = (p: Project) => pending[p.vault_id] ?? (p.access ?? []).includes(m.id);
  const follows = (p: Project) => roles[p.vault_id] ?? (p.policy?.followers ?? []).includes(m.id);
  const getsNew = news ?? m.new_projects ?? true;
  const read = projects.filter(reads);
  const readCount = read.length;
  const following = read.filter(follows);
  // Projects where the machine you're on can change this machine's role. A
  // follower may step down but never up.
  const canSet = (p: Project, follower: boolean) => !!p.policy?.admin || (m.self && follower);
  const blockedBy = read.find((p) => follows(p) && !canSet(p, false))?.policy?.set_by;

  const run = async (key: string, fn: () => Promise<unknown>, after: () => void) => {
    setBusy(key);
    setError(null);
    try {
      await fn();
      after();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setBusy(null);
    }
  };

  const toggle = (p: Project, give: boolean) => {
    if (!give && confirm?.vault_id !== p.vault_id) {
      setConfirm(p);
      return;
    }
    if (give) setConfirm(null);
    run(
      p.vault_id,
      () => api.setAccess(p.vault_id, m.id, give),
      () => {
        setConfirm(null);
        setPending((x) => ({ ...x, [p.vault_id]: give }));
      },
    );
  };

  const setRole = async (ps: Project[], follower: boolean, key = `role-${follower}`) => {
    const todo = ps.filter((p) => follows(p) !== follower && canSet(p, follower));
    await run(key, async () => {
      for (const [n, p] of todo.entries()) {
        if (todo.length > 1) setDone({ n, of: todo.length });
        await api.setFollower(p.vault_id, m.id, follower);
        setRoles((x) => ({ ...x, [p.vault_id]: follower }));
      }
    }, () => {});
    setDone(null);
  };
  const injectOnly = m.self && status.mode === "inject";

  return (
    <Modal width={600} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title" style={{ display: "flex", alignItems: "center", gap: 10 }}>
            {m.self ? <Laptop size={22} /> : <Server size={22} />}
            {m.name}
          </h2>
          <p className="p-desc">
            {m.self ? "This machine" : machineOnline(m) ? `Seen ${ago(m.last_seen)} ago` : m.last_seen && !m.last_seen.startsWith("0001") ? `Offline for ${ago(m.last_seen)}` : "Not synced yet"}
            <span className="dot-sep">·</span>
            reads {plural(readCount, "project")}
            {(m.version || m.older) && <span className="dot-sep">·</span>}
            {m.older ? <span style={{ color: "var(--warn)" }}>Portal from before alpha.7: update it</span> : m.version && <span className="p-mono">portal {m.version}</span>}
          </p>
        </div>
        <Esc onClick={close} />
      </div>

      <div className="modal-body">
        {readCount > 0 && !injectOnly && (
          <div className="machine-fact">
            <span className="p-label">sends its edits</span>
            <span style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              <span>
                {following.length === 0 ? (
                  <>
                    <span style={{ fontWeight: 500 }}>Yes, as soon as they're saved.</span>{" "}
                    <span className="p-secondary">Worktrees Portal fills in keep theirs until pushed.</span>
                  </>
                ) : following.length === readCount ? (
                  <>
                    <span style={{ fontWeight: 500 }}>No, it's a follower.</span>{" "}
                    <span className="p-secondary">It receives every change and keeps its own edits until <span className="p-mono">portal push</span>.</span>
                  </>
                ) : (
                  <>
                    <span style={{ fontWeight: 500 }}>
                      Follows in {following.length} of {plural(readCount, "project")}.
                    </span>{" "}
                    <span className="p-secondary">Set for each project below.</span>
                  </>
                )}
              </span>
              <span className="machine-actions">
                {following.length < readCount && read.some((p) => canSet(p, true)) && (
                  <Button variant="ghost" onClick={() => setRole(read, true)} disabled={busy !== null} busy={busy === "role-true"} busyLabel="Changing…">
                    Make it a follower
                  </Button>
                )}
                {following.length > 0 && following.some((p) => canSet(p, false)) && (
                  <Button variant="ghost" onClick={() => setRole(read, false)} disabled={busy !== null} busy={busy === "role-false"} busyLabel="Changing…">
                    Make it a source
                  </Button>
                )}
                {blockedBy && m.self && (
                  <span className="p-secondary">{blockedBy} made this machine a follower: only a machine that sends can change that.</span>
                )}
              </span>
            </span>
          </div>
        )}

        <div className="machine-fact">
          <span className="p-label">new projects</span>
          <span className="machine-check">
            <Checkbox
              checked={getsNew}
              disabled={m.self || busy !== null}
              busy={busy === "news"}
              label="Gets every new project"
              onChange={(on) => run("news", () => api.setNewProjects(m.id, on), () => setNews(on))}
            />
            <span>
              <span style={{ fontWeight: 500 }}>Gets every new project</span>{" "}
              <span className="p-secondary">{m.self ? "Projects you make here are always on this machine." : getsNew ? "" : "Only the projects ticked below."}</span>
            </span>
          </span>
        </div>

        <div>
          <div className="p-label" style={{ padding: "4px 0 8px" }}>projects it reads</div>
          <div className="choices">
            {projects.map((p) => {
              const on = reads(p);
              const asking = confirm?.vault_id === p.vault_id;
              return (
                <div key={p.vault_id} className="choice" style={asking ? { alignItems: "flex-start", paddingTop: 12, paddingBottom: 12 } : undefined}>
                  <Checkbox
                    checked={on}
                    disabled={m.self || busy !== null}
                    busy={busy === p.vault_id && !on}
                    label={`${m.name} reads ${p.name}`}
                    onChange={(give) => toggle(p, give)}
                  />
                  <span style={{ display: "flex", flexDirection: "column", gap: 4, flex: 1, minWidth: 0 }}>
                    <span style={{ fontWeight: 500 }}>{p.name}</span>
                    {asking && (
                      <span className="p-secondary" style={{ whiteSpace: "normal" }}>
                        {p.name} moves to a new key that {m.name} doesn't get. It has already seen the {plural(p.secrets, "secret")} in it: change those at
                        their source if you don't trust it.
                      </span>
                    )}
                  </span>
                  {on && !asking && !injectOnly && (
                    <Segmented
                      label={`${m.name} in ${p.name}`}
                      value={follows(p) ? "follows" : "sends"}
                      options={[
                        { value: "sends", label: "sends" },
                        { value: "follows", label: "follows" },
                      ]}
                      disabled={busy !== null || !canSet(p, !follows(p))}
                      busy={busy === `role-${p.vault_id}` ? (follows(p) ? "sends" : "follows") : null}
                      title={!canSet(p, !follows(p)) ? "Only a machine that sends in this project can change this" : undefined}
                      onChange={(v) => setRole([p], v === "follows", `role-${p.vault_id}`)}
                    />
                  )}
                  {asking ? (
                    <span style={{ display: "flex", gap: 8 }}>
                      <Button variant="ghost" onClick={() => setConfirm(null)} disabled={busy !== null}>Keep</Button>
                      <Button variant="danger" onClick={() => toggle(p, false)} disabled={busy !== null} busy={busy === p.vault_id} busyLabel="Taking it away">
                        Take it away
                      </Button>
                    </span>
                  ) : (
                    <span className="p-label">
                      {busy === p.vault_id ? <Working label="giving it the key…" /> : on ? <><StatusSquare tone="ok" /> reads it</> : "no access"}
                    </span>
                  )}
                </div>
              );
            })}
          </div>
        </div>
        <ErrorLine error={error} />
      </div>

      <ModalFoot
        working={done ? `changing project ${done.n + 1} of ${done.of}…` : !!confirm && busy === confirm.vault_id && `moving ${confirm.name} to a new key…`}
        value={done ? done.n / done.of : undefined}
        note={
          !m.self ? (
            <button className="link danger-link" onClick={remove} disabled={busy !== null}>
              Remove {m.name}…
            </button>
          ) : (
            "a machine can't take projects away from itself"
          )
        }
      >
        <Button onClick={close}>Done</Button>
      </ModalFoot>
    </Modal>
  );
}
