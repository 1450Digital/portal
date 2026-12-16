import { type ReactNode, useEffect, useState } from "react";
import { Button, Logo, StatusSquare } from "@portal/ui";
import { type Setup, setup as loadSetup, startDaemon } from "../api";
import { AppUpdateLine } from "./AppUpdateLine";
import { CommandBox, ErrorLine } from "./common";

/**
 * Shown while no daemon answers on this machine's socket. Polling continues,
 * so the app moves on by itself once the daemon is up.
 *
 * Signing in stays in the terminal (it prints the recovery kit, and the
 * pairing code flow is a terminal one on servers too). Once this machine is
 * on an account, the app starts the daemon itself with the CLI it carries.
 */
export function NotRunning() {
  const [s, setS] = useState<Setup | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let alive = true;
    const poll = () =>
      loadSetup()
        .then((v) => alive && setS(v))
        .catch(() => {});
    poll();
    const t = setInterval(poll, 3000);
    return () => {
      alive = false;
      clearInterval(t);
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

  // Not on an account yet: the terminal does that part.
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
    <Shell>
      <h1 className="p-title" style={{ fontSize: 36, lineHeight: "40px" }}>
        Portal isn't running on this machine
      </h1>
      <p className="p-desc">
        The app shows what the Portal daemon sees. Start it once and it keeps this machine in sync from login on.
      </p>
      {canStart && (
        <div style={{ display: "flex", flexDirection: "column", alignItems: "flex-start", gap: 10 }}>
          <Button onClick={start} disabled={busy}>
            {busy ? "Starting…" : "Start Portal"}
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
      <Waiting label={busy ? "starting the daemon…" : "waiting for the daemon…"} />
    </Shell>
  );
}

function Shell({ children }: { children: ReactNode }) {
  return (
    <div className="window">
      <div className="titlebar" data-tauri-drag-region />
      <div className="notrunning">
        <Logo size={28} />
        {children}
        <AppUpdateLine />
      </div>
    </div>
  );
}

function Waiting({ label }: { label: string }) {
  return (
    <div className="sidebar-status" style={{ padding: 0 }}>
      <StatusSquare tone="empty" />
      <span className="p-label">{label}</span>
    </div>
  );
}
