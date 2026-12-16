import { useEffect, useMemo, useState } from "react";
import { Bone, Button, Chip, Logo, Mosaic, Progress, Skeleton, StatusSquare, usePending } from "@portal/ui";
import { type ImportCandidate, api, pickFolder, plural, shortPath, shortProject } from "../api";
import { Checkbox, CommandBox, ErrorLine } from "./common";

const id = (c: ImportCandidate) => `${c.root}\u0000${c.path}`;

// Where the scan looks by default (internal/daemon ImportRoots), for the
// "nothing found" explanation.
const DEFAULT_ROOTS = "~/code, ~/Developer, ~/projects, ~/src and the like";

const inApp = typeof window !== "undefined" && !!window.__TAURI_INTERNALS__;

export function Onboarding({ onDone, onJoin, synced, relay }: { onDone: () => void; onJoin: () => void; synced: () => Promise<void>; relay?: string }) {
  const [found, setFiles] = useState<ImportCandidate[] | null>(null);
  const [roots, setRoots] = useState<string[]>([]);
  const [home, setHome] = useState<string | undefined>();
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [added, setAdded] = useState<string | null>(null); // the folder just chosen
  const [adding, setAdding] = useState(false);
  const [picking, setPicking] = useState(false); // the folder panel is open
  const scan = usePending(!found && !error);
  const files = scan.on ? null : found;
  const importing = usePending(busy);

  const show = (r: { files: ImportCandidate[] | null; roots: string[] | null; home: string }) => {
    const fs = r.files ?? [];
    setFiles(fs);
    setRoots(r.roots ?? []);
    setHome(r.home || undefined);
    // Pre-select what is safe: git-ignored and not on Portal yet.
    setChosen(new Set(fs.filter((f) => f.ignored && !f.known).map(id)));
  };

  useEffect(() => {
    api
      .scanImports()
      .then(show)
      .catch((e) => setError(String(e instanceof Error ? e.message : e)));
  }, []);

  const addFolder = async () => {
    setError(null);
    setPicking(true);
    const dir = await pickFolder().catch(() => null);
    setPicking(false);
    if (!dir) return;
    setAdding(true);
    try {
      show(await api.addRoot(dir));
      setAdded(dir);
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
    } finally {
      setAdding(false);
    }
  };

  const selectable = useMemo(() => (files ?? []).filter((f) => !f.known), [files]);
  const picked = selectable.filter((f) => chosen.has(id(f)));
  const projects = new Set(picked.map((f) => f.root)).size;
  const all = picked.length === selectable.length && selectable.length > 0;

  const run = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.import(picked.map((f) => ({ root: f.root, path: f.path })));
      await synced(); // so the fleet has them when it opens
      onDone();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  const where = roots.map((r) => shortPath(r, 40, home)).join(", ");
  const known = (files ?? []).length - selectable.length;
  const empty = files !== null && selectable.length === 0;
  // Something new in the folder just chosen?
  const addedFound = !!added && selectable.some((f) => f.root === added || f.root.startsWith(added + "/"));

  return (
    <div className="window onboarding">
      <div className="titlebar" data-tauri-drag-region style={{ position: "absolute", left: 0, right: 0, border: 0 }} />
      <aside className="onboarding-brand">
        <div className="onboarding-mosaic">
          <Mosaic width={360} height={320} cell={40} palette="brand" seed={11} fade={0.2} />
          <div className="onboarding-logo">
            <Logo />
            <span style={{ fontWeight: 600 }}>Portal</span>
          </div>
        </div>
        <div className="onboarding-pitch">
          <h1 className="p-title" style={{ fontSize: 36, lineHeight: "40px" }}>
            Your dev environment, on every machine.
          </h1>
          <ol className="onboarding-steps">
            <li className="done">
              <Chip tone="ok">01</Chip>
              <span>Create your account</span>
            </li>
            <li>
              <Chip tone="brand">02</Chip>
              <span>Import what's on this Mac</span>
            </li>
            <li className="todo">
              <Chip tone="empty">03</Chip>
              <span>Add your other machines</span>
            </li>
          </ol>
        </div>
      </aside>

      <main className="onboarding-main">
        <div className="onboarding-running">
          <StatusSquare tone="ok" />
          <span className="p-label">
            Portal is running on this Mac{relay ? ` · synced with ${relay.replace(/^https?:\/\//, "")}` : ""}
          </span>
        </div>
        <div className="heading">
          <h1 className="p-title" style={{ fontSize: 32, lineHeight: "36px" }}>
            {files === null
              ? "Looking for env files…"
              : empty
                ? known > 0
                  ? "Everything here is on Portal"
                  : "No env files found yet"
                : `${plural(selectable.length, known ? "new env file" : "env file")} on this Mac`}
          </h1>
          <p className="p-desc">
            {files === null
              ? "Checking your code folders for env files in git projects."
              : roots.length
                ? `Looked in ${where}.`
                : `Portal looks in ${DEFAULT_ROOTS}, and this Mac has none of them.`}
            {files !== null && !empty && " Each file is matched to a project by its git remote and encrypted here before it leaves."}
            {known > 0 && ` ${known} ${known === 1 ? "is" : "are"} on Portal already.`}
          </p>
        </div>

        {empty && (
          <div className="onboarding-empty">
            {added && !addedFound && (
              <p className="p-desc">
                Nothing new in {shortPath(added, 48, home)}. Portal finds git projects with an untracked .env up to three
                folders deep. If macOS asked whether Portal may access that folder, allow it (System Settings → Privacy
                &amp; Security → Files and Folders) and choose it again.
              </p>
            )}
            {inApp && (
              <div style={{ display: "flex", flexDirection: "column", alignItems: "flex-start", gap: 8 }}>
                <span className="p-label">projects somewhere else?</span>
                <Button onClick={addFolder} disabled={picking} busy={adding} busyLabel="Looking…">
                  Choose a folder…
                </Button>
                <span className="p-label">Portal looks there now, and keeps watching it for new clones.</span>
              </div>
            )}
            <div style={{ width: 460, display: "flex", flexDirection: "column", gap: 8 }}>
              <span className="p-label">or, in a project's folder</span>
              <CommandBox command="portal init" />
            </div>
          </div>
        )}

        {scan.on && <ImportSkeleton shown={scan.shown} />}

        {files && files.length > 0 && (
          <div className="table import">
            <div className="table-head">
              <Checkbox
                label="Select all"
                checked={all}
                mixed={!all && picked.length > 0}
                onChange={(v) => setChosen(v ? new Set(selectable.map(id)) : new Set())}
              />
              <span className="p-label">{picked.length} of {selectable.length} selected</span>
              <span className="p-label">project</span>
              <span className="p-label" style={{ textAlign: "right" }}>contents</span>
            </div>
            {files.map((f) => {
              const on = chosen.has(id(f));
              return (
                <div key={id(f)} className={f.known ? "table-row muted" : "table-row"}>
                  <Checkbox
                    label={f.path}
                    checked={on || f.known}
                    disabled={f.known}
                    onChange={(v) =>
                      setChosen((s) => {
                        const n = new Set(s);
                        if (v) n.add(id(f));
                        else n.delete(id(f));
                        return n;
                      })
                    }
                  />
                  <span className="p-mono import-path" title={`${f.root}/${f.path}`}>
                    {shortPath(`${f.root}/${f.path}`, 56, home)}
                  </span>
                  <span className="p-secondary">{shortProject(f.project)}</span>
                  <span style={{ textAlign: "right" }}>
                    {f.known ? (
                      <span className="p-label">on Portal</span>
                    ) : !f.ignored ? (
                      <Chip tone="warn">not in .gitignore</Chip>
                    ) : (
                      <span className="p-label">{plural(f.vars, "var")}</span>
                    )}
                  </span>
                </div>
              );
            })}
          </div>
        )}
        <ErrorLine error={error} />
        <div style={{ flex: 1 }} />
        {empty ? (
          <div className="onboarding-foot">
            <Button variant="ghost" onClick={onJoin}>
              Join with a code
            </Button>
            <span style={{ flex: 1 }} />
            <Button variant="ghost" onClick={onDone}>
              Continue to Portal
            </Button>
          </div>
        ) : (
          <div className="onboarding-foot">
            {files !== null && (
              <span className="p-label">
                {plural(picked.length, "file")} · {plural(projects, "project")}
              </span>
            )}
            {inApp && files !== null && (
              <Button variant="ghost" onClick={addFolder} disabled={picking || busy} busy={adding} busyLabel="Looking…">
                Add a folder…
              </Button>
            )}
            <span className="onboarding-progress">
              {importing.shown && <Progress label="Encrypting and sending" />}
            </span>
            <Button variant="ghost" onClick={onJoin} disabled={busy}>
              Join with a code
            </Button>
            <Button variant="ghost" onClick={onDone} disabled={busy}>
              Skip for now
            </Button>
            <Button onClick={run} disabled={picked.length === 0} busy={busy} busyLabel="Encrypting…">
              Import and encrypt
            </Button>
          </div>
        )}
      </main>
    </div>
  );
}

/** The table of env files while the folders are being looked through. */
function ImportSkeleton({ shown }: { shown: boolean }) {
  return (
    <Skeleton label="Looking for env files" shown={shown} className="table import">
      <div className="table-head">
        <Bone w={16} rows={4} at={0} />
        <Bone w={104} line={14} at={1} />
        <span className="p-label">project</span>
        <span className="p-label" style={{ textAlign: "right" }}>contents</span>
      </div>
      {[188, 232, 164, 208].map((w, i) => (
        <div key={w} className="table-row">
          <Bone w={16} rows={4} at={i * 2 + 1} />
          <Bone w={w} at={i * 2 + 2} />
          <Bone w={88} at={i * 2 + 3} />
          <span style={{ textAlign: "right" }}>
            <Bone w={40} at={i * 2 + 5} />
          </span>
        </div>
      ))}
    </Skeleton>
  );
}
