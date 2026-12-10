import { Activity, Bot, ChevronsUpDown, Copy, FolderGit2, Plus, Server, Settings, Users } from "lucide-react";
import type { ReactNode } from "react";
import { Button, Logo, Mosaic, SectionHeader, StatusSquare } from "@portal/ui";

const INSTALL = "curl -fsSL portal.sh/install | sh && portal join";

const nav: { label: string; icon: ReactNode; active?: boolean }[] = [
  { label: "Fleet", icon: <Server size={15} />, active: true },
  { label: "Projects", icon: <FolderGit2 size={15} /> },
  { label: "Activity", icon: <Activity size={15} /> },
  { label: "Agent access", icon: <Bot size={15} /> },
  { label: "Team", icon: <Users size={15} /> },
  { label: "Settings", icon: <Settings size={15} /> },
];

export function App() {
  return (
    <div className="window">
      {/* 38px drag region; macOS traffic lights overlay it (titleBarStyle: Overlay) */}
      <div className="titlebar" data-tauri-drag-region />
      <div className="body">
        <aside className="sidebar">
          <div className="workspace">
            <Logo />
            <span className="workspace-name">Personal</span>
            <ChevronsUpDown size={13} color="var(--text-5)" />
          </div>
          {nav.map((item) => (
            <div key={item.label} className={item.active ? "nav nav-active" : "nav"}>
              {item.icon}
              {item.label}
            </div>
          ))}
          <div className="p-label sidebar-label">projects</div>
          <div className="nav nav-muted">none yet</div>
          <div style={{ flex: 1 }} />
          <div className="p-hairline" />
          <div className="sidebar-status">
            <StatusSquare tone="empty" />
            <span className="p-label">daemon not running</span>
          </div>
        </aside>

        <main className="main">
          <header className="topbar">
            <span className="p-label" style={{ flex: 1 }}>
              personal <span className="crumb-sep">/</span> <span style={{ color: "var(--text-2)" }}>fleet</span>
            </span>
            <Button icon={<Plus size={14} />}>Add machine</Button>
          </header>

          <div className="content">
            <div className="heading">
              <h1 className="p-title">Fleet</h1>
              <p className="p-desc">Every machine your agents run on, and whether it matches the others.</p>
            </div>

            <div className="stats">
              <Stat label="machines" value="1" note="this mac" />
              <Stat label="secrets" value="0" note="nothing imported yet" />
              <Stat label="last sync" value="—" note="no relay yet" />
              <Stat label="conflicts" value="0" note="all clear" />
            </div>

            <section>
              <SectionHeader index="01" tone="brand" title="Add your first machine" hint="a laptop, a VPS, a CI runner" />
              <div className="pairing">
                <Mosaic width={640} height={128} cell={32} palette="brand" seed={7} />
                <div className="pairing-command">
                  <span className="p-mono" style={{ flex: 1 }}>
                    <span style={{ color: "var(--text-5)" }}>$</span> {INSTALL}
                  </span>
                  <Copy size={13} color="var(--text-4)" />
                </div>
              </div>
              <p className="p-label" style={{ marginTop: 12 }}>
                run it on the new machine, then approve the three words here
              </p>
            </section>
          </div>
        </main>
      </div>
    </div>
  );
}

function Stat({ label, value, note }: { label: string; value: string; note: string }) {
  return (
    <div className="stat">
      <span className="p-label">{label}</span>
      <span className="p-num">{value}</span>
      <span className="p-secondary">{note}</span>
    </div>
  );
}
