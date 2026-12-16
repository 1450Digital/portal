import { Bot, Plus } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { Bone, Busy, Button, SectionHeader, Skeleton, StatusSquare, type Tone, usePending } from "@portal/ui";
import { NotRunning, type AgentEvent, type AgentSession, type AgentSessions, type Model, type Status, ago, api, plural, shortProject } from "../api";
import { CommandBox, ErrorLine, Stat, StatBone, Topbar } from "./common";

/** This machine's agent sessions, polled while the screen is open. */
export function useSessions(every = 2000): [AgentSessions | null, string | null, () => void] {
  const [data, setData] = useState<AgentSessions | null>(null);
  const [error, setError] = useState<string | null>(null);
  const load = useCallback(() => {
    api.sessions().then(
      (d) => {
        setData(d);
        setError(null);
      },
      // The window says when the daemon is away; what's here stays meanwhile.
      (e) => !(e instanceof NotRunning) && setError(String(e instanceof Error ? e.message : e)),
    );
  }, []);
  useEffect(() => {
    load();
    const t = setInterval(load, every);
    return () => clearInterval(t);
  }, [load, every]);
  return [data, error, load];
}

const today = (t: string) => new Date(t).toDateString() === new Date().toDateString();

function scope(s: AgentSession): string {
  const keys = s.keys ?? [];
  if (keys.length === 0) return `every key in ${(s.files ?? []).join(" + ")}`;
  return keys.length <= 2 ? keys.join(", ") : `${keys.slice(0, 2).join(", ")} +${keys.length - 2}`;
}

const eventLook: Record<AgentEvent["action"], { tone: Tone; word: string }> = {
  list: { tone: "ok", word: "allowed" },
  run: { tone: "ok", word: "allowed" },
  reveal: { tone: "ok", word: "revealed" },
  refused: { tone: "danger", word: "denied" },
  created: { tone: "agent", word: "session" },
  revoked: { tone: "warn", word: "revoked" },
};

function describeEvent(e: AgentEvent): { verb: string; what: string; rest?: string } {
  const keys = (e.keys ?? []).join(", ");
  switch (e.action) {
    case "list":
      return { verb: "listed", what: "key names", rest: e.detail };
    case "run":
      return { verb: "ran", what: e.detail ?? "", rest: keys ? `with ${(e.keys ?? []).length} secrets` : undefined };
    case "reveal":
      return { verb: "read", what: keys };
    case "refused":
      return { verb: "tried", what: keys || (e.detail ?? "").split(":")[0], rest: (e.detail ?? "").split(": ").slice(1).join(": ") };
    case "created": {
      // detail: "<project>: <scope>, until <time>"
      const [project, rest = ""] = (e.detail ?? "").split(": ");
      return { verb: "started", what: shortProject(project), rest: rest.split(", until")[0] };
    }
    case "revoked":
      return { verb: "revoked", what: e.detail ?? "" };
  }
}

export function AgentsView({ model, status, newSession }: { model: Model; status: Status; newSession: () => void }) {
  const [data, error, reload] = useSessions();
  const loading = usePending(!data && !error);
  const [revoking, setRevoking] = useState<string | null>(null);
  const [revokeError, setRevokeError] = useState<string | null>(null);
  // Live sessions first; within each group, as the daemon sorts them.
  const sessions = [...(data?.sessions ?? [])].sort((a, b) => Number(b.state === "active") - Number(a.state === "active"));
  const log = data?.log ?? [];
  const live = sessions.filter((s) => s.state === "active");
  const names = Object.fromEntries(sessions.map((s) => [s.id, s.name || s.id]));
  const keysInUse = new Set(live.flatMap((s) => (s.keys?.length ? s.keys : [`*${s.vault_id}`]))).size;
  const everyKey = live.some((s) => !s.keys?.length);
  const usesToday = log.filter((e) => today(e.at) && (e.action === "run" || e.action === "reveal" || e.action === "list")).length;
  const refusedToday = log.filter((e) => today(e.at) && e.action === "refused");
  const projectName = (vault: string, id: string) => (model.projects ?? []).find((p) => p.vault_id === vault)?.name ?? shortProject(id);

  const revoke = async (s: AgentSession) => {
    setRevoking(s.id);
    setRevokeError(null);
    try {
      await api.revokeSession(s.id);
      reload();
    } catch (e) {
      setRevokeError(String(e instanceof Error ? e.message : e));
    } finally {
      setRevoking(null);
    }
  };

  return (
    <>
      <Topbar crumbs={["personal", "agent access"]}>
        <Button icon={<Plus size={14} />} onClick={newSession} disabled={(model.projects ?? []).length === 0}>
          New session
        </Button>
      </Topbar>
      <div className="content">
        <div className="heading">
          <h1 className="p-title">Agent access</h1>
          <p className="p-desc">Agents use secrets through Portal without seeing them. Every use is logged here, and a revoke stops a session at its next call.</p>
        </div>

        {loading.on ? (
          <AgentsSkeleton shown={loading.shown} />
        ) : (
          <>
            <div className="stats">
              <Stat label="live sessions" value={live.length} note={`on ${status.machine}`} />
              <Stat
                label="secrets in use"
                value={everyKey ? "all" : keysInUse}
                note={everyKey ? "a session has every key of its files" : "scoped per session"}
              />
              <Stat label="uses today" value={usesToday} note="lists, runs and reads · all logged" />
              {refusedToday.length > 0 ? (
                <Stat label="denied today" value={refusedToday.length} tone="danger" note={(refusedToday[0].keys ?? [])[0] ?? refusedToday[0].detail?.split(":")[0] ?? ""} />
              ) : (
                <Stat label="denied today" value={0} note="nothing refused" />
              )}
            </div>

            <section>
              <SectionHeader index="01" tone="agent" title="Sessions" hint="this machine" />
              {sessions.length === 0 ? (
                <div className="empty agents-empty">
                  <span className="p-secondary" style={{ whiteSpace: "normal" }}>
                    No sessions yet. A session lets an agent list a project's keys and run commands with them set, with the values masked in what it reads back.
                  </span>
                  <span style={{ width: 300, flexShrink: 0 }}>
                    <CommandBox command="portal session new --name claude" />
                  </span>
                </div>
              ) : (
                <div className="table">
                  <div className="table-head table-agents">
                    <span className="p-label">agent</span>
                    <span className="p-label">project</span>
                    <span className="p-label">secrets in scope</span>
                    <span className="p-label">may read</span>
                    <span className="p-label" style={{ textAlign: "right" }}>last use</span>
                    <span />
                  </div>
                  {sessions.map((s) => {
                    const active = s.state === "active";
                    return (
                      <div key={s.id} className="table-row table-agents" style={active ? undefined : { color: "var(--text-4)" }}>
                        <span className="agent-cell">
                          <span className={active ? "agent-badge" : "agent-badge agent-badge-off"}>
                            <Bot size={13} />
                          </span>
                          <span style={{ display: "flex", flexDirection: "column", minWidth: 0 }}>
                            <span style={{ fontWeight: 500, color: active ? "var(--text)" : "var(--text-4)" }}>{s.name || s.id}</span>
                            <span className="p-label">
                              {active ? `until ${new Date(s.expires).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}` : s.state}
                            </span>
                          </span>
                        </span>
                        <span>{projectName(s.vault_id, s.project)}</span>
                        <span className="p-mono" title={(s.keys ?? []).join(", ")}>{scope(s)}</span>
                        <span className="p-mono">{(s.reveal ?? []).length ? (s.reveal ?? []).join(", ") : <span style={{ color: "var(--text-5)" }}>none</span>}</span>
                        <span className="p-label" style={{ textAlign: "right" }}>
                          {s.last ? `${ago(s.last)} · ${plural(s.uses, "use")}` : "not used"}
                          {s.refused > 0 && <span style={{ color: "var(--danger)" }}> · {s.refused} denied</span>}
                        </span>
                        <span style={{ textAlign: "right" }}>
                          {active && (
                            <button className="link danger-link" onClick={() => revoke(s)} disabled={revoking !== null} aria-busy={revoking === s.id || undefined}>
                              <Busy on={revoking === s.id} label="Revoking…">
                                Revoke
                              </Busy>
                            </button>
                          )}
                        </span>
                      </div>
                    );
                  })}
                </div>
              )}
              <ErrorLine error={revokeError ?? error} />
            </section>

            <section>
              <SectionHeader index="02" tone="brand" title="Access log" hint="every use, allowed or not · never a value" />
              {log.length === 0 ? (
                <div className="empty"><span className="p-secondary">Nothing logged yet.</span></div>
              ) : (
                <div className="rows">
                  {log.slice(0, 60).map((e, i) => {
                    const look = eventLook[e.action];
                    const d = describeEvent(e);
                    return (
                      <div key={`${e.at}-${i}`} className="row log-row">
                        <span className="p-label log-time">{new Date(e.at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>
                        <span className="log-who">{e.session ? names[e.session] ?? e.session : "you"} <span className="p-label">· {status.machine}</span></span>
                        <span className="log-what">
                          <span className="p-label">{d.verb}</span> <span className="p-mono" style={{ color: "var(--text)" }}>{d.what}</span>
                          {d.rest && <span className="p-label"> · {d.rest}</span>}
                        </span>
                        <span className="log-result">
                          <StatusSquare tone={look.tone} />
                          <span className="p-label" style={look.tone === "danger" ? { color: "var(--danger)" } : undefined}>{look.word}</span>
                        </span>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>
          </>
        )}
      </div>
    </>
  );
}

/** The sessions and the log before the first answer. */
function AgentsSkeleton({ shown }: { shown: boolean }) {
  return (
    <Skeleton label="Loading agent sessions" shown={shown} className="skeleton-sections">
      <div className="stats">
        {["live sessions", "secrets in use", "uses today", "denied today"].map((l, i) => (
          <StatBone key={l} label={l} at={i * 2} note={[96, 124, 148, 92][i]} />
        ))}
      </div>
      <section>
        <SectionHeader index="01" tone="agent" title="Sessions" hint="this machine" />
        <div className="table">
          <div className="table-head table-agents">
            <span className="p-label">agent</span>
            <span className="p-label">project</span>
            <span className="p-label">secrets in scope</span>
            <span className="p-label">may read</span>
            <span className="p-label" style={{ textAlign: "right" }}>last use</span>
            <span />
          </div>
          {[52, 40, 64].map((w, i) => (
            <div key={w} className="table-row table-agents">
              <span className="agent-cell">
                <Bone w={24} line={24} rows={6} at={i * 2} />
                <span style={{ display: "flex", flexDirection: "column" }}>
                  <Bone w={w} at={i * 2 + 1} />
                  <Bone w={104} line={14} at={i * 2 + 2} />
                </span>
              </span>
              <Bone w={92} at={i * 2 + 2} />
              <Bone w={112} at={i * 2 + 3} />
              <Bone w={36} at={i * 2 + 4} />
              <span style={{ textAlign: "right" }}>
                <Bone w={72} at={i * 2 + 5} />
              </span>
              <span />
            </div>
          ))}
        </div>
      </section>
      <section>
        <SectionHeader index="02" tone="brand" title="Access log" hint="every use, allowed or not · never a value" />
        <div className="rows">
          {[180, 132, 212, 156].map((w, i) => (
            <div key={w} className="row log-row">
              <Bone w={36} at={i * 2} />
              <Bone w={120} at={i * 2 + 1} />
              <Bone w={w} at={i * 2 + 2} />
              <span className="log-result">
                <Bone w={64} at={i * 2 + 5} />
              </span>
            </div>
          ))}
        </div>
      </section>
    </Skeleton>
  );
}
