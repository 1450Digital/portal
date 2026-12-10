import { useEffect, useMemo, useState } from "react";
import { Button, Chip, Logo, Mosaic } from "@portal/ui";
import { type ImportCandidate, api, plural, shortPath, shortProject } from "../api";
import { Checkbox, ErrorLine } from "./common";

const id = (c: ImportCandidate) => `${c.root}\u0000${c.path}`;

export function Onboarding({ onDone }: { onDone: () => void }) {
  const [files, setFiles] = useState<ImportCandidate[] | null>(null);
  const [roots, setRoots] = useState<string[]>([]);
  const [home, setHome] = useState<string | undefined>();
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api
      .scanImports()
      .then((r) => {
        const fs = r.files ?? [];
        setFiles(fs);
        setRoots(r.roots ?? []);
        setHome(r.home || undefined);
        // Pre-select what is safe: git-ignored and not on Portal yet.
        setChosen(new Set(fs.filter((f) => f.ignored && !f.known).map(id)));
      })
      .catch((e) => setError(String(e instanceof Error ? e.message : e)));
  }, []);

  const selectable = useMemo(() => (files ?? []).filter((f) => !f.known), [files]);
  const picked = selectable.filter((f) => chosen.has(id(f)));
  const projects = new Set(picked.map((f) => f.root)).size;
  const all = picked.length === selectable.length && selectable.length > 0;

  const run = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.import(picked.map((f) => ({ root: f.root, path: f.path })));
      onDone();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  const where = roots.length ? roots.map((r) => shortPath(r, 40, home)).join(", ") : "your code folders";
  const known = (files ?? []).length - selectable.length;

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
        <div className="heading" style={{ paddingTop: 40 }}>
          <h1 className="p-title" style={{ fontSize: 32, lineHeight: "36px" }}>
            {files === null
              ? "Looking for env files…"
              : selectable.length === 0
                ? "Nothing new to import"
                : `${plural(selectable.length, known ? "new env file" : "env file")} on this Mac`}
          </h1>
          <p className="p-desc">
            Scanned {where}. Each is matched to a project by its git remote and encrypted here before it leaves.
            {known > 0 && ` ${known} ${known === 1 ? "is" : "are"} on Portal already.`}
          </p>
        </div>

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
        <div className="onboarding-foot">
          <span className="p-label">
            {plural(picked.length, "file")} · {plural(projects, "project")}
          </span>
          <span style={{ flex: 1 }} />
          <Button variant="ghost" onClick={onDone}>
            Skip for now
          </Button>
          <Button onClick={run} disabled={busy || picked.length === 0}>
            {busy ? "Encrypting…" : "Import and encrypt"}
          </Button>
        </div>
      </main>
    </div>
  );
}
