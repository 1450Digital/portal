import { SectionHeader, StatusSquare, type Tone } from "@portal/ui";
import { type Model, type Status, ago, tilde } from "../api";
import { ActivityList } from "./Fleet";
import { Topbar } from "./common";

const actionTone: Record<string, Tone> = {
  pulled: "ok",
  pushed: "ok",
  added: "ok",
  merged: "ok",
  filled: "ok",
  conflict: "danger",
  behind: "warn",
  skipped: "empty",
};

export function ActivityView({ status, model }: { status: Status; model: Model }) {
  const local = [...(status.activity ?? [])].reverse();
  return (
    <>
      <Topbar crumbs={["personal", "activity"]} />
      <div className="content">
        <div className="heading">
          <h1 className="p-title">Activity</h1>
          <p className="p-desc">Every change across your projects, and what this machine did about it.</p>
        </div>
        <section>
          <SectionHeader index="01" tone="agent" title="Changes" hint="from every machine, newest first" />
          <ActivityList items={model.history ?? []} />
        </section>
        <section>
          <SectionHeader index="02" tone="ok" title="This machine" hint={`since the daemon started ${ago(status.started)} ago`} />
          {local.length === 0 ? (
            <div className="empty"><span className="p-secondary">Nothing to do yet.</span></div>
          ) : (
            <div className="rows">
              {local.map((a, i) => (
                <div key={i} className="row">
                  <span className="p-label row-time">{ago(a.at)}</span>
                  <StatusSquare tone={actionTone[a.action] ?? "empty"} />
                  <span className="p-mono">{a.action}</span>
                  <span className="p-secondary">
                    {tilde(a.root)}
                    {a.path && `/${a.path}`}
                  </span>
                  <span style={{ flex: 1 }} />
                  <span className="p-label" style={{ maxWidth: 360, overflow: "hidden", textOverflow: "ellipsis" }}>
                    {a.detail}
                  </span>
                </div>
              ))}
            </div>
          )}
        </section>
      </div>
    </>
  );
}
