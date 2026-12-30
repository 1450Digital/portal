import { useEffect, useState } from "react";
import { Bone, Button, Chip, Skeleton, StatusSquare, usePending } from "@portal/ui";
import { type ConflictRef, type ConflictView, type Side, ago, api, shortProject } from "../api";
import { CommandBox, ErrorLine, Esc, Modal, ModalFoot } from "./common";

export function ConflictDialog({ conflict, close, settled }: { conflict: ConflictRef; close: () => void; settled: () => Promise<void> }) {
  const [fetched, setView] = useState<ConflictView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [picks, setPicks] = useState<Record<string, Side>>({});
  const [busy, setBusy] = useState(false);
  const loading = usePending(!fetched && !error);
  const view = loading.on ? null : fetched;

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
      await settled(); // the conflict is gone from the screens behind this one
      close();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  // Which keys is known before their values are.
  const names = view ? keys.map((k) => k.key) : (conflict.keys ?? []);
  const title =
    names.length <= 1
      ? `${names[0] && names[0] !== "(whole file)" ? names[0] : conflict.path} changed on two machines`
      : `${names.length} keys changed on two machines`;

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
            {title}
          </h2>
          {loading.on && (
            <div className="legend" style={{ justifyContent: "flex-start", ...(loading.shown ? {} : { visibility: "hidden" }) }}>
              <Bone w={84} at={0} />
              <Bone w={148} at={1} />
              <Bone w={92} at={2} />
            </div>
          )}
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
        {loading.on && <ConflictSkeleton keys={Math.min(3, names.length || 1)} own={!!names[0] && names[0] !== "(whole file)"} shown={loading.shown} />}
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
                  <EachCard on={picks[k.key] === "own"} onPick={() => setPicks((p) => ({ ...p, [k.key]: "own" }))} me={view.me} them={k.them || view.them} suggested />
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
                    name={k.them || view.them}
                    note={`${ago(k.them_at || view.them_at)} ago`}
                    value={k.theirs}
                  />
                </div>
                {view.held && !k.host_like && (
                  <EachCard on={picks[k.key] === "own"} onPick={() => setPicks((p) => ({ ...p, [k.key]: "own" }))} me={view.me} them={k.them || view.them} />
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
        {keys.some((k) => /•/.test(k.mine + k.theirs)) && (
          <div className="conflict-show">
            <span className="p-label">values stay masked here · to compare them, in the project's folder</span>
            <CommandBox command={`portal resolve ${conflict.path} --show`} />
          </div>
        )}
        <ErrorLine error={error} />
      </div>

      <ModalFoot
        working={busy && "settling it and syncing…"}
        note={view?.settles === false ? "this machine may not settle with its own value" : "both versions stay in the vault's history"}
      >
        <Button variant="ghost" onClick={close} disabled={busy}>
          Decide later
        </Button>
        <Button onClick={apply} disabled={!ready} busy={busy} busyLabel="Applying…">
          Apply and sync
        </Button>
      </ModalFoot>
    </Modal>
  );
}

/** The choices for each key, before their values are read. A key can also be kept as each machine's own. */
function ConflictSkeleton({ keys, own, shown }: { keys: number; own: boolean; shown: boolean }) {
  return (
    <Skeleton label="Loading both versions" shown={shown} className="skeleton-keys">
      {Array.from({ length: keys }, (_, i) => (
        <div key={i} className="conflict-key">
          <Bone w={180} line={14} at={i * 3} />
          <div className="sides">
            {[84, 60].map((w, j) => (
              <div key={w} className="side side-bone">
                <span className="side-head">
                  <Bone w={12} rows={3} at={i * 3 + j * 2 + 1} />
                  <Bone w={w} at={i * 3 + j * 2 + 1} />
                  <Bone w={100} at={i * 3 + j * 2 + 2} />
                </span>
                <span className="side-value">
                  <Bone w={140 - j * 24} line={16} at={i * 3 + j * 2 + 3} />
                </span>
              </div>
            ))}
          </div>
          {own && (
            <div className="side side-each side-bone">
              <span className="side-head">
                <Bone w={12} rows={3} at={i * 3 + 4} />
                <Bone w={172} at={i * 3 + 5} />
              </span>
              <span className="side-each-note">
                <Bone w={620} line={16} at={i * 3 + 6} />
                <Bone w={48} line={16} at={i * 3 + 7} />
              </span>
            </div>
          )}
        </div>
      ))}
    </Skeleton>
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
