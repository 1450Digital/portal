import { useEffect, useState } from "react";
import { Button, Chip, StatusSquare } from "@portal/ui";
import { type ConflictRef, type ConflictView, type Side, ago, api, shortProject } from "../api";
import { ErrorLine, Esc, Modal } from "./common";

export function ConflictDialog({ conflict, close }: { conflict: ConflictRef; close: () => void }) {
  const [view, setView] = useState<ConflictView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [picks, setPicks] = useState<Record<string, Side>>({});
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api
      .conflict(conflict.root, conflict.path)
      .then(setView)
      .catch((e) => setError(String(e instanceof Error ? e.message : e)));
  }, [conflict.root, conflict.path]);

  const keys = view?.keys ?? [];
  const merged = view?.merged ?? [];
  const ready = keys.length > 0 && keys.every((k) => picks[k.key]);

  const apply = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.resolve({ root: conflict.root, path: conflict.path, keep: picks });
      close();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  const title =
    keys.length === 1
      ? keys[0].key === "(whole file)"
        ? `${conflict.path} changed on two machines`
        : `${keys[0].key} changed on two machines`
      : `${keys.length} keys changed on two machines`;

  return (
    <Modal width={760} onClose={close}>
      <div className="modal-head">
        <div style={{ display: "flex", flexDirection: "column", gap: 12, minWidth: 0 }}>
          <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
            <Chip tone="danger">conflict</Chip>
            <span className="p-mono" style={{ color: "var(--text-3)" }}>
              {shortProject(conflict.project)}/{conflict.path}
            </span>
          </div>
          <h2 className="modal-title" style={{ fontSize: 32, lineHeight: "36px" }}>
            {view ? title : "Loading…"}
          </h2>
          {view && (
            <div className="legend" style={{ justifyContent: "flex-start" }}>
              <span><StatusSquare tone="empty" /> {view.unchanged} unchanged</span>
              {merged.length > 0 ? (
                <span><StatusSquare tone="ok" /> {merged.length} merged automatically</span>
              ) : (view.keys ?? []).some((k) => k.key === "(whole file)") ? (
                <span><StatusSquare tone="ok" /> 0 merged automatically</span>
              ) : (
                <span><StatusSquare tone="ok" /> the rest syncs meanwhile</span>
              )}
              <span style={{ color: "var(--text)" }}><StatusSquare tone="danger" /> {keys.length} need{keys.length === 1 ? "s" : ""} you</span>
            </div>
          )}
        </div>
        <Esc onClick={close} />
      </div>

      <div className="modal-body">
        {view && (
          <>
            {keys.map((k) => (
              <div key={k.key} className="conflict-key">
                <div className="p-label">
                  {keys.length > 1 && <span style={{ color: "var(--text)" }}>{k.key} · </span>}
                  base{view.base_at && !view.base_at.startsWith("0001") ? ` · ${ago(view.base_at)} ago` : ""}
                  <span style={{ color: "var(--text-5)", marginLeft: 10 }}>{k.base}</span>
                </div>
                {view.held && k.host_like && (
                  <EachCard on={picks[k.key] === "own"} onPick={() => setPicks((p) => ({ ...p, [k.key]: "own" }))} me={view.me} them={view.them} suggested />
                )}
                <div className="sides">
                  <SideCard
                    on={picks[k.key] === "mine"}
                    onPick={() => setPicks((p) => ({ ...p, [k.key]: "mine" }))}
                    name={view.me}
                    note={view.settles === false ? "can't settle here" : "this machine · on disk"}
                    value={k.mine}
                    disabled={view.settles === false}
                  />
                  <SideCard
                    on={picks[k.key] === "theirs"}
                    onPick={() => setPicks((p) => ({ ...p, [k.key]: "theirs" }))}
                    name={view.them}
                    note={`${ago(view.them_at)} ago`}
                    value={k.theirs}
                  />
                </div>
                {view.held && !k.host_like && (
                  <EachCard on={picks[k.key] === "own"} onPick={() => setPicks((p) => ({ ...p, [k.key]: "own" }))} me={view.me} them={view.them} />
                )}
              </div>
            ))}

            {merged.length > 0 && (
              <div>
                <div className="p-label" style={{ paddingBottom: 8 }}>merged automatically</div>
                <div className="rows">
                  {merged.map((m) => (
                    <div key={m.key} className="row">
                      <span style={{ width: 62 }}>
                        <Chip tone={m.how === "added" ? "ok" : m.how === "changed" ? "warn" : "danger"}>{m.how}</Chip>
                      </span>
                      <span className="p-mono" style={{ width: 190 }}>{m.key}</span>
                      <span className="p-label">from {m.from}</span>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </>
        )}
        <ErrorLine error={error} />
      </div>

      <div className="modal-foot">
        <span className="p-label">
          {view?.settles === false ? "this machine may not settle with its own value" : "both versions stay in the vault's history"}
        </span>
        <span style={{ flex: 1 }} />
        <Button variant="ghost" onClick={close}>
          Decide later
        </Button>
        <Button onClick={apply} disabled={!ready || busy}>
          {busy ? "Applying…" : "Apply and sync"}
        </Button>
      </div>
    </Modal>
  );
}

/** The third choice: no single value; each machine keeps its own. */
function EachCard({ on, onPick, me, them, suggested }: { on: boolean; onPick: () => void; me: string; them: string; suggested?: boolean }) {
  return (
    <button role="radio" aria-checked={on} className={on ? "side side-each side-on" : "side side-each"} onClick={onPick}>
      <span className="side-head">
        <span className={on ? "radio radio-on" : "radio"} />
        <span style={{ fontWeight: 500 }}>Each machine keeps its own</span>
        {suggested && <span className="p-label" style={{ color: "var(--brand-text)" }}>looks like it belongs to one machine</span>}
      </span>
      <span className="p-secondary" style={{ whiteSpace: "normal" }}>
        {me} keeps its value as its own; {them} and every other machine keep theirs. Undo it with Use shared on the project.
      </span>
    </button>
  );
}

function SideCard({ on, onPick, name, note, value, disabled }: { on: boolean; onPick: () => void; name: string; note: string; value: string; disabled?: boolean }) {
  return (
    <button
      role="radio"
      aria-checked={on}
      className={on ? "side side-on" : "side"}
      onClick={onPick}
      disabled={disabled}
      title={disabled ? "An admin chose who settles this project's conflicts with their own value, and this machine isn't one" : undefined}
    >
      <span className="side-head">
        <span className={on ? "radio radio-on" : "radio"} />
        <span style={{ fontWeight: 500 }}>{name}</span>
        <span className="p-label">{note}</span>
      </span>
      <span className="p-mono side-value">{value}</span>
    </button>
  );
}
