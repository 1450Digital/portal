import { Laptop, Server } from "lucide-react";
import { type FormEvent, useState } from "react";
import { Button, Chip, Mosaic, StatusSquare, Waiting, usePending } from "@portal/ui";
import { type Model, type PairingRequest, type PairingResult, api, plural } from "../api";
import { Checkbox, CommandBox, ErrorLine, Esc, Modal, ModalFoot, Segmented } from "./common";

export const INSTALL_URL = "https://github.com/1450Digital/portal/releases/latest/download/install.sh";

const CODE = /^\d{1,3}-[a-z]+-[a-z]+$/;

type Step =
  | { at: "code" }
  | { at: "waiting" }
  | { at: "review"; req: PairingRequest }
  | { at: "approving"; req: PairingRequest }
  | { at: "done"; result: PairingResult; req: PairingRequest };

export function AddMachine({ model, relay, close }: { model: Model; relay: string; close: () => void }) {
  const projects = model.projects ?? [];
  const [code, setCode] = useState("");
  const [step, setStep] = useState<Step>({ at: "code" });
  const [error, setError] = useState<string | null>(null);
  const [chosen, setChosen] = useState<Set<string>>(() => new Set(projects.map((p) => p.vault_id)));
  const [mode, setMode] = useState<"files" | "inject">("files");
  // Usually the other machine answers at once; after a moment, say who we wait for.
  const calling = usePending(step.at === "waiting", { delay: 1500 });

  const normalized = code.trim().toLowerCase().replace(/\s+/g, "-");
  const command = `curl -fsSL ${INSTALL_URL} | sh -s -- --relay ${relay}`;

  const check = async (e: FormEvent) => {
    e.preventDefault();
    if (step.at !== "code") return;
    if (!CODE.test(normalized)) {
      setError("Codes look like 7-guitar-ocean: a number and two words.");
      return;
    }
    setError(null);
    setStep({ at: "waiting" });
    try {
      const req = await api.beginPairing(normalized);
      setMode(req.mode);
      setStep({ at: "review", req });
    } catch (err) {
      setError(String(err instanceof Error ? err.message : err));
      setStep({ at: "code" });
    }
  };

  const decide = async (approve: boolean) => {
    if (step.at !== "review") return close();
    const req = step.req;
    if (!approve) {
      api.decidePairing(req.id, { approve: false }).catch(() => {});
      return close();
    }
    setStep({ at: "approving", req });
    try {
      const all = chosen.size === projects.length;
      const result = await api.decidePairing(req.id, { approve: true, vaults: all ? null : [...chosen], mode });
      if (result.error) throw new Error(result.error);
      setStep({ at: "done", result, req });
    } catch (err) {
      setError(String(err instanceof Error ? err.message : err));
      setStep({ at: "code" });
    }
  };

  const cancel = () => {
    if (step.at === "review") api.decidePairing(step.req.id, { approve: false }).catch(() => {});
    close();
  };

  const req = step.at === "review" || step.at === "approving" || step.at === "done" ? step.req : null;
  const secrets = projects.filter((p) => chosen.has(p.vault_id)).reduce((n, p) => n + p.secrets, 0);

  return (
    <Modal width={604} onClose={cancel}>
      <div className="modal-head">
        <div>
          <h2 className="modal-title">Add a machine</h2>
          <p className="p-desc">A laptop, a VPS, a CI runner. Anywhere your agents run.</p>
        </div>
        <Esc onClick={cancel} />
      </div>

      {step.at === "done" ? (
        <div className="modal-body">
          <div className="done">
            <StatusSquare tone="ok" size={14} />
            <div>
              <div style={{ fontWeight: 600 }}>{step.result.machine ?? step.req.name} is in.</div>
              <p className="p-secondary" style={{ whiteSpace: "normal" }}>
                It can open {plural(step.result.projects ?? 0, "project")}
                {mode === "inject" ? " and keeps secrets off disk: run agents there with portal run." : ". On that machine, portal daemon install keeps it in sync from now on."}
              </p>
            </div>
          </div>
        </div>
      ) : (
        <div className="modal-body">
          <div className="step">
            <div className="step-head">
              <Chip tone="ok">01</Chip>
              <span className="step-title">Run this on the new machine</span>
              <span style={{ flex: 1 }} />
              <span className="p-label">linux · macos</span>
            </div>
            <CommandBox command={command} wrap />
          </div>

          <div className="step">
            <div className="step-head">
              <Chip tone={req ? "brand" : "empty"}>02</Chip>
              <span className="step-title">{req ? "Check it's the machine you expect" : "Enter the three words it shows"}</span>
            </div>
            {req ? (
              <>
                <div className="words">
                  <Mosaic width={496} height={128} cell={32} palette="brand" seed={req.name.length * 13 + 5} />
                  <div className="words-card">
                    <div className="words-meta">
                      {req.os === "darwin" ? <Laptop size={14} /> : <Server size={14} />}
                      <span style={{ fontWeight: 500 }}>{req.name}</span>
                      <span className="p-label">
                        {req.os} · {req.arch}
                        {req.address && ` · ${req.address}`}
                      </span>
                    </div>
                    <div className="words-code">{normalized}</div>
                  </div>
                </div>
                <p className="p-label" style={{ whiteSpace: "normal" }}>
                  The code proved it's the machine that showed these words. If the name or address looks wrong, cancel.
                </p>
              </>
            ) : (
              <form className="code-form" onSubmit={check}>
                <input
                  className="input p-mono"
                  autoFocus
                  placeholder="7-guitar-ocean"
                  value={code}
                  spellCheck={false}
                  autoCapitalize="off"
                  autoComplete="off"
                  onChange={(e) => setCode(e.target.value)}
                  disabled={step.at === "waiting"}
                />
                <Button type="submit" variant="ghost" busy={step.at === "waiting"} busyLabel="Connecting" disabled={!code.trim()}>
                  Continue
                </Button>
              </form>
            )}
            <ErrorLine error={error} />
          </div>

          <div className={req ? "step" : "step step-off"}>
            <div className="step-head">
              <Chip tone="empty">03</Chip>
              <span className="step-title">Choose what it gets</span>
            </div>
            <div className="choices">
              {projects.map((p) => {
                const on = chosen.has(p.vault_id);
                return (
                  <label key={p.vault_id} className="choice">
                    <Checkbox
                      label={p.name}
                      checked={on}
                      disabled={!req}
                      onChange={(v) =>
                        setChosen((s) => {
                          const n = new Set(s);
                          if (v) n.add(p.vault_id);
                          else n.delete(p.vault_id);
                          return n;
                        })
                      }
                    />
                    <span style={{ color: on ? "var(--text)" : "var(--text-4)", fontWeight: 500 }}>{p.name}</span>
                    <span style={{ flex: 1 }} />
                    <span className="p-label">
                      {plural(p.files?.length ?? 0, "file")} · {plural(p.secrets, "secret")}
                    </span>
                  </label>
                );
              })}
              <div className="choice">
                <div>
                  <div style={{ fontWeight: 500 }}>How secrets arrive</div>
                  <div className="p-secondary">Agent machines should never hold .env files.</div>
                </div>
                <span style={{ flex: 1 }} />
                <Segmented
                  value={mode}
                  onChange={(v) => req && setMode(v)}
                  options={[
                    { value: "files", label: "files on disk" },
                    { value: "inject", label: "inject only", tone: "agent" },
                  ]}
                />
              </div>
            </div>
          </div>
        </div>
      )}

      <ModalFoot
        working={step.at === "approving" && `giving ${step.req.name} its keys…`}
        note={
          step.at === "done" ? (
            "approved · added to your device chain"
          ) : req ? (
            `${plural(chosen.size, "project")} · ${plural(secrets, "secret")}`
          ) : calling.shown ? (
            <Waiting label="waiting for the machine that shows this code…" />
          ) : (
            "nothing decrypts there until you approve"
          )
        }
      >
        {step.at === "done" ? (
          <Button onClick={close}>Done</Button>
        ) : (
          <>
            <Button variant="ghost" onClick={() => decide(false)}>
              Cancel
            </Button>
            <Button onClick={() => decide(true)} disabled={step.at !== "review" || chosen.size === 0} busy={step.at === "approving"} busyLabel="Approving…">
              {req ? `Approve ${req.name}` : "Approve"}
            </Button>
          </>
        )}
      </ModalFoot>
    </Modal>
  );
}
