import { Button, Chip, Progress } from "@portal/ui";
import { installAppUpdate, useAppUpdate } from "../api";
import { appUpdateView } from "../updates";

/** The app's update where Settings can't be reached: with no daemon, a newer
 *  Portal may be just what's needed. Nothing while there's nothing to install. */
export function AppUpdateLine() {
  const app = useAppUpdate();
  const view = app && appUpdateView(app, null);
  if (!view || view.action !== "install") return null;
  return (
    <div className="update-line">
      <div className="update-line-row">
        {view.chip && <Chip tone="warn">{view.chip}</Chip>}
        {view.status && (
          <span className="p-label" style={{ color: "var(--text-2)" }}>
            {view.status}
          </span>
        )}
        <span style={{ flex: 1 }} />
        <Button variant="ghost" busy={view.busy} busyLabel="Updating…" onClick={installAppUpdate}>
          {view.button}
        </Button>
      </div>
      {view.busy && (
        <div style={{ marginTop: 12 }}>
          <Progress tone="brand" value={view.progress ?? undefined} label="Updating Portal" />
        </div>
      )}
      {app.install_error && view.error && <p className="error-line">{view.error}</p>}
    </div>
  );
}
