import { useState } from "react";
import { Button, Chip, StatusSquare } from "@portal/ui";
import { type Model, type Project, type Status, api, plural } from "../api";
import { CommandBox, ErrorLine, Esc, Modal, Segmented } from "./common";

const TTLS = [
  { value: "1h", label: "1 hour" },
  { value: "8h", label: "8 hours" },
  { value: "24h", label: "1 day" },
  { value: "168h", label: "7 days" },
] as const;

type TTL = (typeof TTLS)[number]["value"];

/** Make an agent session; its token is shown once, in the commands to use it. */
export function NewSession({ model, status, close }: { model: Model; status: Status; close: () => void }) {
  const projects = (model.projects ?? []).filter((p) => (p.files ?? []).some((f) => f.path === ".env" || f.path === ".env.local"));
  const [project, setProject] = useState<Project | undefined>(projects[0]);
  const [name, setName] = useState("claude");
  const [ttl, setTtl] = useState<TTL>("8h");
  const [reveal, setReveal] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [made, setMade] = useState<{ token: string; name: string; project: string } | null>(null);

  const keys = [
    ...new Set(
      (project?.files ?? [])
        .filter((f) => f.path === ".env" || f.path === ".env.local")
        .flatMap((f) => (f.keys ?? []).map((k) => k.key)),
    ),
  ].sort();

  const create = async () => {
    if (!project) return;
    setBusy(true);
    setError(null);
    try {
      const r = await api.newSession({ name: name.trim(), vault_id: project.vault_id, reveal, ttl });
      setMade({ token: r.token, name: r.session.name || r.session.id, project: project.name });
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setBusy(false);
    }
  };

  const exe = status.exe || "portal";

  if (made) {
    return (
      <Modal width={640} onClose={close}>
        <div className="modal-head">
          <div>
            <h2 className="modal-title">{made.name} can use {made.project}</h2>
            <p className="p-desc">Give the agent this token. It's shown once: Portal keeps only a hash of it.</p>
          </div>
          <Esc onClick={close} />
        </div>
        <div className="modal-body">
          <div>
            <div className="p-label" style={{ paddingBottom: 8 }}>claude code</div>
            <CommandBox wrap command={`claude mcp add portal -e PORTAL_SESSION=${made.token} -- ${exe} mcp`} />
          </div>
          <div>
            <div className="p-label" style={{ paddingBottom: 8 }}>any other MCP client</div>
            <CommandBox
              wrap
              prompt=""
              command={JSON.stringify({ mcpServers: { portal: { command: exe, args: ["mcp"], env: { PORTAL_SESSION: made.token } } } })}
            />
          </div>
          <ul className="consequences">
            <li><StatusSquare tone="agent" /> <span>It can list the keys and run commands with them set. Values are masked in what it reads back.</span></li>
            <li><StatusSquare tone="agent" /> <span>{reveal.length ? <>It may read <span className="p-mono">{reveal.join(", ")}</span>, and nothing else.</> : "It can't read any value."}</span></li>
            <li><StatusSquare tone="warn" /> <span>It isn't a sandbox: a process running as you can read what you can.</span></li>
          </ul>
        </div>
        <div className="modal-foot">
          <span className="p-label">revoke it any time on this screen</span>
          <span style={{ flex: 1 }} />
          <Button onClick={close}>Done</Button>
        </div>
      </Modal>
    );
  }

  return (
    <Modal width={640} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">New agent session</h2>
          <p className="p-desc">The agent uses this project's secrets without seeing them.</p>
        </div>
        <Esc onClick={close} />
      </div>
      <div className="modal-body">
        <div className="form-row">
          <label className="p-label" htmlFor="session-name">name</label>
          <input id="session-name" className="input" value={name} onChange={(e) => setName(e.target.value)} spellCheck={false} autoComplete="off" placeholder="claude" />
        </div>

        <div className="form-row" style={{ alignItems: "flex-start" }}>
          <span className="p-label" style={{ paddingTop: 12 }}>project</span>
          <div className="choices" style={{ flex: 1 }}>
            {projects.map((p) => (
              <button
                key={p.vault_id}
                className="choice choice-button"
                role="radio"
                aria-checked={project?.vault_id === p.vault_id}
                onClick={() => {
                  setProject(p);
                  setReveal([]);
                }}
              >
                <span className={project?.vault_id === p.vault_id ? "radio radio-on" : "radio"} />
                <span style={{ fontWeight: 500 }}>{p.name}</span>
                <span style={{ flex: 1 }} />
                <span className="p-label">{plural(p.secrets, "secret")}</span>
              </button>
            ))}
          </div>
        </div>

        <div className="form-row" style={{ alignItems: "flex-start" }}>
          <span className="p-label" style={{ paddingTop: 4 }}>may read</span>
          <div style={{ flex: 1 }}>
            <div className="keychips">
              {keys.map((k) => {
                const on = reveal.includes(k);
                return (
                  <button key={k} className="keychip-button" aria-pressed={on} onClick={() => setReveal((r) => (on ? r.filter((x) => x !== k) : [...r, k]))}>
                    <Chip tone={on ? "agent" : "empty"}>{k}</Chip>
                  </button>
                );
              })}
            </div>
            <p className="p-secondary" style={{ marginTop: 8, whiteSpace: "normal" }}>
              {reveal.length ? `It can read ${plural(reveal.length, "value")}; it uses the rest without seeing them.` : "It uses every key without seeing a value. Click a key to let it read that one: pick only values that are safe in a transcript."}
            </p>
          </div>
        </div>

        <div className="form-row">
          <span className="p-label">lasts</span>
          <Segmented value={ttl} options={TTLS.map((t) => ({ value: t.value, label: t.label, tone: "agent" as const }))} onChange={setTtl} />
        </div>
        <ErrorLine error={error} />
      </div>
      <div className="modal-foot">
        <span className="p-label">on {status.machine} · every use logged</span>
        <span style={{ flex: 1 }} />
        <Button variant="ghost" onClick={close}>Cancel</Button>
        <Button onClick={create} disabled={!project} busy={busy} busyLabel="Making…">
          Make session
        </Button>
      </div>
    </Modal>
  );
}
