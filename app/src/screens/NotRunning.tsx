import { Logo, StatusSquare } from "@portal/ui";
import { CommandBox } from "./common";

/** Shown while no daemon answers on this machine's socket. Polling continues. */
export function NotRunning() {
  return (
    <div className="window">
      <div className="titlebar" data-tauri-drag-region />
      <div className="notrunning">
        <Logo size={28} />
        <h1 className="p-title" style={{ fontSize: 36, lineHeight: "40px" }}>
          Portal isn't running on this machine
        </h1>
        <p className="p-desc">
          The app shows what the Portal daemon sees. Start it once and it keeps this machine in sync from login on.
        </p>
        <div style={{ width: 520, display: "flex", flexDirection: "column", gap: 10 }}>
          <span className="p-label">already set up</span>
          <CommandBox command="portal daemon install" />
          <span className="p-label" style={{ marginTop: 10 }}>
            new here
          </span>
          <CommandBox command="portal login --relay https://your-relay" />
        </div>
        <div className="sidebar-status" style={{ padding: 0 }}>
          <StatusSquare tone="empty" />
          <span className="p-label">waiting for the daemon…</span>
        </div>
      </div>
    </div>
  );
}
