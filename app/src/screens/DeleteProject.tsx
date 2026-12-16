import { useState } from "react";
import { Button, StatusSquare } from "@portal/ui";
import { type Project, api, plural } from "../api";
import { ErrorLine, Esc, Modal, ModalFoot } from "./common";

/** Delete a project from Portal. Typing its name confirms. */
export function DeleteProject({ project: p, close, deleted }: { project: Project; close: () => void; deleted: () => Promise<void> }) {
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const ok = typed.trim() === p.name;

  const remove = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.deleteProject(p.vault_id);
      await deleted();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  return (
    <Modal width={540} onClose={close}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">Delete {p.name}?</h2>
          <p className="p-desc">It stops syncing on every machine.</p>
        </div>
        <Esc onClick={close} />
      </div>
      <div className="modal-body">
        <ul className="consequences">
          <li><StatusSquare tone="ok" /> <span>Files already on your machines stay where they are.</span></li>
          <li><StatusSquare tone="ok" /> <span>Every machine forgets its checkouts of it on its next sync.</span></li>
          <li><StatusSquare tone="danger" /> <span>Its {plural(p.secrets, "secret")} leave the app and can't be synced again. <span className="p-mono">portal init</span> in the repo starts a new, empty project.</span></li>
        </ul>
        <label className="p-label" htmlFor="confirm-name" style={{ display: "block", paddingBottom: 8 }}>
          type <span style={{ color: "var(--text)" }}>{p.name}</span> to confirm
        </label>
        <input
          id="confirm-name"
          className="input"
          style={{ width: "100%" }}
          autoFocus
          autoComplete="off"
          spellCheck={false}
          value={typed}
          onChange={(e) => setTyped(e.target.value)}
          onKeyDown={(e) => e.key === "Enter" && ok && !busy && remove()}
        />
        <ErrorLine error={error} />
      </div>
      <ModalFoot working={busy && "taking it off Portal and your machines…"} note={<span className="p-mono">{p.id}</span>}>
        <Button variant="ghost" onClick={close} disabled={busy}>Cancel</Button>
        <Button variant="danger" onClick={remove} disabled={!ok} busy={busy} busyLabel="Deleting…">
          Delete project
        </Button>
      </ModalFoot>
    </Modal>
  );
}
