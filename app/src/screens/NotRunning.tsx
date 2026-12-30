import { type ReactNode, useEffect, useState } from "react";
import { Button, Logo, PortalLoader, Waiting, usePending } from "@portal/ui";
import { type Setup, setup as loadSetup, startDaemon } from "../api";
import { poll } from "../poll";
import { AppUpdateLine } from "./AppUpdateLine";
import { CommandBox, ErrorLine } from "./common";
import { FirstRun, kitUnsaved } from "./FirstRun";

/** How long a started daemon gets to answer. */
const START_WAIT = 20_000;

/**
 * Shown while no daemon answers on this machine's socket. Polling continues,
 * so the app moves on by itself once the daemon is up.
 *
 * The packaged app carries the CLI: it puts this machine on an account
 * (FirstRun) and starts the daemon itself. A build without it (tauri dev)
 * says what to type instead.
 */
export function NotRunning() {
  // undefined: not known yet. Reading the terminal's PATH can take a few seconds.
  const [s, setS] = useState<Setup | null | undefined>(undefined);
  const asking = usePending(s === undefined);
  const [busy, setBusy] = useState(false);
  // An account is being made here: stay until its kit is saved.
  const [settingUp, setSettingUp] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let alive = true;
    const ask = () =>
      loadSetup()
        .then((v) => alive && setS(v))
        .catch(() => alive && setS((v) => v ?? null));
    const stop = poll(ask, 3000);
    return () => {
      alive = false;
      stop();
    };
  }, []);

  const cmd = s?.command ?? "portal";
  const canStart = !!s?.bundled && !!s?.logged_in;

  const start = async () => {
    setBusy(true);
    setError(null);
    try {
      await startDaemon();
    } catch (e) {
      setError(String(e instanceof Error ? e.message : e));
      setBusy(false);
    }
  };

  // Started, but it never answered: say so instead of starting forever.
  useEffect(() => {
    if (!busy) return;
    const t = setTimeout(() => {
      setBusy(false);
      setError("Portal started, but isn't answering. portal doctor in a terminal says what's wrong.");
    }, START_WAIT);
    return () => clearTimeout(t);
  }, [busy]);

  if (s === undefined || asking.on) {
    return (
      <div className="window">
        <div className="titlebar" data-tauri-drag-region />
        {asking.shown && <PortalLoader center label="looking for Portal on this machine…" />}
      </div>
    );
  }

  if (s?.bundled && (!s.logged_in || settingUp || (!busy && kitUnsaved()))) {
    return (
      <FirstRun
        loggedIn={s.logged_in}
        command={cmd}
        working={setSettingUp}
        done={() => {
          setS({ ...s, logged_in: true });
          setSettingUp(false);
          start();
        }}
      />
    );
  }

  // Not on an account yet, and no CLI in here to do it with.
  if (s && !s.logged_in) {
    return (
      <Shell>
        <h1 className="p-title" style={{ fontSize: 36, lineHeight: "40px" }}>
          Set up Portal on this machine
        </h1>
        <p className="p-desc">
          Connect this machine in a terminal. When that's done, come back here: the app takes it from there.
        </p>
        <div style={{ width: 560, display: "flex", flexDirection: "column", gap: 10 }}>
          <span className="p-label">your first machine</span>
          <CommandBox command={`${cmd} login --relay https://your-relay`} />
          <span className="p-label" style={{ marginTop: 10 }}>
            adding this machine to your account
          </span>
          <CommandBox command={`${cmd} join --relay https://your-relay`} />
        </div>
        <Waiting label="waiting for this machine to join…" />
      </Shell>
    );
  }

  return (
    <Shell busy={busy}>
      <h1 className="p-title" style={{ fontSize: 36, lineHeight: "40px" }}>
        {busy ? "Starting Portal…" : "Portal isn't running on this machine"}
      </h1>
      <p className="p-desc">
        The app shows what the Portal daemon sees. Start it once and it keeps this machine in sync from login on.
      </p>
      {canStart && (
        <div style={{ display: "flex", flexDirection: "column", alignItems: "flex-start", gap: 10 }}>
          <Button onClick={start} busy={busy} busyLabel="Starting…">
            Start Portal
          </Button>
          <ErrorLine error={error} />
        </div>
      )}
      <div style={{ width: 560, display: "flex", flexDirection: "column", gap: 10 }}>
        {canStart ? (
          <span className="p-label">or in a terminal</span>
        ) : (
          <span className="p-label">already set up</span>
        )}
        <CommandBox command={`${cmd} daemon install`} />
        {!s && (
          <>
            <span className="p-label" style={{ marginTop: 10 }}>
              new here
            </span>
            <CommandBox command={`${cmd} login --relay https://your-relay`} />
          </>
        )}
      </div>
      {busy ? <span className="p-label">this takes a few seconds</span> : <Waiting label="waiting for the daemon…" />}
    </Shell>
  );
}

function Shell({ busy, children }: { busy?: boolean; children: ReactNode }) {
  return (
    <div className="window">
      <div className="titlebar" data-tauri-drag-region />
      <div className="notrunning">
        {busy ? <PortalLoader size={30} /> : <Logo size={30} />}
        {children}
        <AppUpdateLine />
      </div>
    </div>
  );
}
