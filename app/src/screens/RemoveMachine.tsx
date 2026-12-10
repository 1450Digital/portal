import { Server } from "lucide-react";
import { useState } from "react";
import { Button, Chip, StatusSquare } from "@portal/ui";
import { type Machine, type RevokeResult, api, plural, shortProject } from "../api";
import { ErrorLine, Esc, Modal } from "./common";

/** Remove a machine: lost, sold, or compromised. */
export function RemoveMachine({ machine, close }: { machine: Machine; close: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<RevokeResult | null>(null);

  const remove = async () => {
    setBusy(true);
    setError(null);
    try {
      setDone(await api.revoke(machine.id));
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  const exposed = Object.entries(done?.exposed ?? {}).sort(([a], [b]) => a.localeCompare(b));

  return (
    <Modal width={560} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">{done ? `${machine.name} is removed` : `Remove ${machine.name}?`}</h2>
          <p className="p-desc">{done ? "Nothing written from now on reaches it." : "For a machine you've lost, sold, or no longer trust."}</p>
        </div>
        <Esc onClick={close} />
      </div>

      <div className="modal-body">
        {!done ? (
          <>
            <div className="words-meta" style={{ gap: 10 }}>
              <Server size={14} />
              <span style={{ fontWeight: 500, color: "var(--text)" }}>{machine.name}</span>
              <span className="p-label">{machine.id.slice(0, 8)}</span>
            </div>
            <ul className="consequences">
              <li><StatusSquare tone="ok" /> The relay stops serving it, right away.</li>
              <li><StatusSquare tone="ok" /> Every project moves to a new key it doesn't have.</li>
              <li><StatusSquare tone="warn" /> It has already seen the secrets it could read. Portal lists them next, so you can change them at their source.</li>
            </ul>
          </>
        ) : exposed.length === 0 ? (
          <p className="p-secondary">It couldn't read any project. Nothing to rotate.</p>
        ) : (
          <div>
            <div className="p-label" style={{ paddingBottom: 10 }}>
              it may have read these: change them where they come from (the Stripe dashboard, your database…)
            </div>
            <div className="rows">
              {exposed.map(([project, keys]) => (
                <div key={project} className="row" style={{ alignItems: "flex-start", padding: "10px 0", gap: 16 }}>
                  <span style={{ fontWeight: 500, width: 140, flexShrink: 0 }}>{shortProject(project)}</span>
                  <span className="keychips">
                    {keys.map((k) => (
                      <Chip key={k} tone="empty">{k}</Chip>
                    ))}
                  </span>
                </div>
              ))}
            </div>
          </div>
        )}
        <ErrorLine error={error} />
      </div>

      <div className="modal-foot">
        <span className="p-label">
          {done
            ? `${plural(done.rotated?.length ?? 0, "project")} on a new key`
            : "to come back, it has to join again"}
        </span>
        <span style={{ flex: 1 }} />
        {done ? (
          <Button onClick={close}>Done</Button>
        ) : (
          <>
            <Button variant="ghost" onClick={close}>Cancel</Button>
            <Button variant="danger" onClick={remove} disabled={busy}>
              {busy ? "Removing…" : "Remove machine"}
            </Button>
          </>
        )}
      </div>
    </Modal>
  );
}
