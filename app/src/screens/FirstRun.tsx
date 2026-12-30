import { type FormEvent, useEffect, useRef, useState } from "react";
import { Button, Mosaic, Waiting } from "@portal/ui";
import { firstRun } from "../api";
import { relayURL } from "../relayurl";
import { AppUpdateLine } from "./AppUpdateLine";
import { Checkbox, CommandBox, ErrorLine, Segmented } from "./common";
import { SetupBrand } from "./SetupBrand";

// Set from the moment an account is asked for until its kit is saved: if the
// app closes in between, nobody has seen the kit, and it's shown only once.
const KIT_UNSAVED = "portal.kit.unsaved";
export const kitUnsaved = () => localStorage.getItem(KIT_UNSAVED) === "1";

type How = "new" | "join";
type Step = { at: "form" } | { at: "no-kit"; why?: string } | { at: "kit"; kit: string } | { at: "code"; code: string };

/**
 * Puts this Mac on an account without a terminal, with the CLI the app
 * carries: a new account and its recovery kit, or a code to enter on a
 * machine that is on one. `done` starts Portal; the import screen follows.
 */
export function FirstRun({ loggedIn, command, working, done }: { loggedIn: boolean; command: string; working: (on: boolean) => void; done: () => void }) {
  const [how, setHow] = useState<How>("new");
  const [step, setStep] = useState<Step>(loggedIn ? { at: "no-kit" } : { at: "form" });
  const [relay, setRelay] = useState("");
  const [token, setToken] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The join being waited for: an answer to one since cancelled is dropped.
  const joining = useRef(0);

  useEffect(() => {
    return () => {
      if (joining.current) firstRun.cancelJoin().catch(() => {});
      joining.current = 0;
    };
  }, []);

  const finish = () => {
    localStorage.removeItem(KIT_UNSAVED);
    done();
  };

  const showKit = (r: { kit?: string; kit_error?: string }) => {
    setToken("");
    setStep(r.kit ? { at: "kit", kit: r.kit } : { at: "no-kit", why: r.kit_error });
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const url = relayURL(relay);
    if (!url) {
      setError("That isn't a relay's address. It looks like relay.example.com, and whoever runs the relay has it.");
      return;
    }
    setError(null);
    setBusy(true);
    try {
      if (how === "new") {
        localStorage.setItem(KIT_UNSAVED, "1");
        working(true);
        showKit(await firstRun.createAccount(url, token.trim(), name.trim()));
      } else {
        const code = await firstRun.join(url, name.trim());
        setStep({ at: "code", code });
        wait(++joining.current);
      }
    } catch (err) {
      if (how === "new") {
        localStorage.removeItem(KIT_UNSAVED); // no account, so no kit
        working(false);
      }
      setError(explain(err, url));
    } finally {
      setBusy(false);
    }
  };

  const wait = async (n: number) => {
    try {
      await firstRun.joined();
      if (joining.current !== n) return;
      joining.current = 0;
      finish();
    } catch (err) {
      if (joining.current !== n) return;
      joining.current = 0;
      setError(explain(err));
      setStep({ at: "form" });
    }
  };

  const cancel = () => {
    joining.current = 0;
    firstRun.cancelJoin().catch(() => {});
    setStep({ at: "form" });
  };

  const makeKit = async () => {
    setBusy(true);
    setError(null);
    working(true);
    try {
      showKit(await firstRun.newKit());
    } catch (err) {
      setError(explain(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="window onboarding">
      <div className="titlebar" data-tauri-drag-region style={{ position: "absolute", left: 0, right: 0, border: 0 }} />
      <SetupBrand step={1} joining={how === "join"} />
      <main className="onboarding-main setup">
        {step.at === "form" && (
          <form className="setup-form" onSubmit={submit}>
            <Head title="Set up Portal on this Mac">
              {how === "new"
                ? "Your account is made here, and its keys never leave your machines. There's no password."
                : "A machine that's already on Portal lets this one in. You'll get a code to enter there."}
            </Head>
            <Segmented
              label="New to Portal, or adding this Mac"
              value={how}
              disabled={busy}
              onChange={(v) => {
                setHow(v);
                setError(null);
              }}
              options={[
                { value: "new", label: "I'm new to Portal" },
                { value: "join", label: "It's on another machine of mine" },
              ]}
            />
            <Field id="setup-relay" label="relay address" value={relay} onChange={setRelay} placeholder="relay.example.com" disabled={busy} autoFocus mono />
            {how === "new" && (
              <Field id="setup-token" label="registration token · from whoever runs the relay" value={token} onChange={setToken} disabled={busy} secret mono />
            )}
            <Field id="setup-name" label="name for this Mac · optional" value={name} onChange={setName} placeholder="its own name" disabled={busy} mono />
            <ErrorLine error={error} />
            <div className="onboarding-foot">
              <Button type="submit" busy={busy} busyLabel={how === "new" ? "Making your account…" : "Getting a code…"} disabled={!relay.trim()}>
                {how === "new" ? "Create account" : "Get a code"}
              </Button>
            </div>
            <details className="setup-other">
              <summary className="p-label">invited by a teammate, or lost every machine?</summary>
              <span className="p-label">in a terminal, with the code they sent you</span>
              <CommandBox command={`${command} team accept <code> --relay https://…`} />
              <span className="p-label">with your recovery kit</span>
              <CommandBox command={`${command} recover --relay https://…`} />
            </details>
          </form>
        )}

        {step.at === "code" && (
          <div className="setup-form">
            <Head title="Enter this code on your other machine">
              In Portal there, choose Add machine. Without the app, run portal approve and the code.
            </Head>
            <div className="words">
              <Mosaic width={560} height={128} cell={32} palette="brand" seed={step.code.length * 13 + 5} />
              <div className="words-card">
                <span className="p-label">works once, for 10 minutes</span>
                <div className="words-code">{step.code}</div>
              </div>
            </div>
            <CommandBox command={`portal approve ${step.code}`} />
            <Waiting label="waiting for your other machine…" />
            <div className="onboarding-foot">
              <Button variant="ghost" onClick={cancel}>
                Cancel
              </Button>
            </div>
          </div>
        )}

        {step.at === "kit" && (
          <div className="setup-form">
            <Head title="Save your recovery kit">
              It's the only way back to your projects if you lose every machine. Portal keeps no copy and shows it once: put it in your password
              manager, or print it.
            </Head>
            <Kit text={step.kit} />
            <div className="setup-check">
              <Checkbox label="I've saved my recovery kit" checked={saved} onChange={setSaved} />
              <span onClick={() => setSaved(!saved)}>I've saved it somewhere safe</span>
            </div>
            <div className="onboarding-foot">
              <Button onClick={finish} disabled={!saved}>
                Start Portal
              </Button>
            </div>
          </div>
        )}

        {step.at === "no-kit" && (
          <div className="setup-form">
            <Head title={step.why ? "Your account has no recovery kit yet" : "Did you save your recovery kit?"}>
              {step.why ? "Your account is made, but making its recovery kit failed." : "Portal closed before you said so, and it's shown only once."} Without one, losing every machine means losing what's on Portal. A new kit
              replaces the first.
            </Head>
            <ErrorLine error={error ?? (step.why ? explain(step.why) : null)} />
            <div className="onboarding-foot">
              <Button onClick={makeKit} busy={busy} busyLabel="Making it…">
                Make a recovery kit
              </Button>
              <Button variant="ghost" onClick={finish} disabled={busy}>
                I have it already
              </Button>
            </div>
          </div>
        )}
        <AppUpdateLine />
      </main>
    </div>
  );
}

function Head({ title, children }: { title: string; children: string | string[] }) {
  return (
    <div className="heading">
      <h1 className="p-title" style={{ fontSize: 32, lineHeight: "36px" }}>
        {title}
      </h1>
      <p className="p-desc">{children}</p>
    </div>
  );
}

function Field(p: {
  id: string;
  label: string;
  value: string;
  onChange: (v: string) => void;
  placeholder?: string;
  disabled?: boolean;
  autoFocus?: boolean;
  secret?: boolean;
  mono?: boolean;
}) {
  return (
    <div className="setup-field">
      <label className="p-label" htmlFor={p.id}>
        {p.label}
      </label>
      <input
        id={p.id}
        className={p.mono ? "input p-mono" : "input"}
        type={p.secret ? "password" : "text"}
        value={p.value}
        placeholder={p.placeholder}
        disabled={p.disabled}
        autoFocus={p.autoFocus}
        spellCheck={false}
        autoCapitalize="off"
        autoComplete="off"
        onChange={(e) => p.onChange(e.target.value)}
      />
    </div>
  );
}

function Kit({ text }: { text: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="setup-kit">
      <pre className="p-mono">{text.trim()}</pre>
      <Button
        variant="ghost"
        onClick={() =>
          navigator.clipboard?.writeText(text).then(() => {
            setCopied(true);
            setTimeout(() => setCopied(false), 1500);
          })
        }
      >
        {copied ? "Copied" : "Copy the kit"}
      </Button>
    </div>
  );
}

function explain(e: unknown, relay?: string): string {
  const s = String(e instanceof Error ? e.message : e);
  if (/is unreachable/.test(s)) return `Can't reach ${relay ?? "the relay"}. Check the address, and that this Mac is online.`;
  return s.charAt(0).toUpperCase() + s.slice(1);
}
