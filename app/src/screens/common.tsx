import { Check, Copy, Minus, RefreshCw } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Bone, Busy, Button, Pixels, Progress, usePending } from "@portal/ui";

export function Topbar({ crumbs, children }: { crumbs: string[]; children?: ReactNode }) {
  return (
    <header className="topbar" data-tauri-drag-region>
      <span className="p-label" style={{ flex: 1 }}>
        {crumbs.map((c, i) => (
          <span key={i}>
            {i > 0 && <span className="crumb-sep"> / </span>}
            <span style={i === crumbs.length - 1 ? { color: "var(--text-2)" } : undefined}>{c}</span>
          </span>
        ))}
      </span>
      {children}
    </header>
  );
}

export function Stat({
  label,
  value,
  note,
  tone,
  onNote,
}: {
  label: string;
  value: ReactNode;
  note: ReactNode;
  tone?: "danger" | "warn";
  onNote?: () => void;
}) {
  return (
    <div className="stat">
      <span className="p-label">{label}</span>
      <span className="p-num" style={tone ? { color: `var(--${tone})` } : undefined}>
        {value}
      </span>
      {onNote ? (
        <button className="p-secondary link" onClick={onNote}>
          {note}
        </button>
      ) : (
        <span className="p-secondary">{note}</span>
      )}
    </div>
  );
}

/** A stat whose number is on its way. */
export function StatBone({ label, at, note = 112 }: { label: string; at: number; note?: number }) {
  return (
    <div className="stat">
      <span className="p-label">{label}</span>
      <Bone w={40} line={40} cell={8} rows={4} at={at} />
      <Bone w={note} line={16} at={at + 1} />
    </div>
  );
}

/** Asks for a sync, and shows it running until its result is on screen. */
export function SyncButton({ sync }: { sync: () => Promise<void> }) {
  const [busy, setBusy] = useState(false);
  // The click itself is the question, so this one answers at once.
  const { on } = usePending(busy, { delay: 0, min: 900 });
  return (
    <Button
      variant="ghost"
      icon={<RefreshCw size={13} />}
      busy={on}
      busyLabel="Syncing…"
      onClick={() => {
        setBusy(true);
        sync().finally(() => setBusy(false));
      }}
    >
      Sync now
    </Button>
  );
}

/** A command line with a copy button. */
export function CommandBox({ command, prompt = "$", wrap }: { command: string; prompt?: string; wrap?: boolean }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className={wrap ? "command command-wrap" : "command"}>
      <span className="p-mono command-text" title={command}>
        <span style={{ color: "var(--text-5)" }}>{prompt}</span> {command}
      </span>
      <button
        className="icon-button"
        aria-label="Copy command"
        onClick={() => {
          navigator.clipboard?.writeText(command).then(() => {
            setCopied(true);
            setTimeout(() => setCopied(false), 1500);
          });
        }}
      >
        {copied ? <Check size={13} color="var(--ok)" /> : <Copy size={13} />}
      </button>
    </div>
  );
}

export function Modal({ width, children, onClose }: { width: number; children: ReactNode; onClose: () => void }) {
  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal" style={{ width }} role="dialog" aria-modal="true">
        {children}
      </div>
    </div>
  );
}

/**
 * A dialog's foot. While a long job runs (a key change, a pairing), a bar
 * crosses its top edge (or fills it, with a `value` from 0 to 1) and the
 * note on the left says what is happening.
 */
export function ModalFoot({ working, value, note, children }: { working?: string | false; value?: number; note: ReactNode; children: ReactNode }) {
  const { shown } = usePending(!!working);
  return (
    <div className="modal-foot">
      {shown && (
        <div className="modal-foot-bar">
          <Progress rows={1} value={value} label={working || "Finishing"} />
        </div>
      )}
      <span className="p-label">{(shown && working) || note}</span>
      <span style={{ flex: 1 }} />
      {children}
    </div>
  );
}

export function Esc({ onClick }: { onClick: () => void }) {
  return (
    <button className="esc" onClick={onClick} aria-label="Close">
      esc
    </button>
  );
}

export function Checkbox({
  checked,
  mixed,
  disabled,
  busy = false,
  onChange,
  label,
}: {
  checked: boolean;
  mixed?: boolean;
  disabled?: boolean;
  /** Its change is on the way: the box fills with pixels, and takes no click. */
  busy?: boolean;
  onChange: (v: boolean) => void;
  label: string;
}) {
  const { on, shown } = usePending(busy);
  return (
    <button
      type="button"
      role="checkbox"
      aria-checked={mixed ? "mixed" : checked}
      aria-label={label}
      aria-busy={on || undefined}
      disabled={disabled && !on}
      className={shown ? "checkbox checkbox-busy" : checked || mixed ? "checkbox checkbox-on" : "checkbox"}
      onClick={() => !on && onChange(!checked)}
    >
      {shown ? <Pixels /> : mixed ? <Minus size={11} strokeWidth={3} /> : checked ? <Check size={11} strokeWidth={3} /> : null}
    </button>
  );
}

export function Segmented<T extends string>({
  value,
  options,
  onChange,
  disabled,
  busy,
  title,
  label,
}: {
  value: T;
  options: { value: T; label: string; tone?: "agent" }[];
  onChange: (v: T) => void;
  disabled?: boolean;
  /** The option being changed to: it shows the pixels, and the rest waits. */
  busy?: T | null;
  title?: string;
  label?: string;
}) {
  return (
    <div className="segmented" role="radiogroup" aria-label={label} aria-disabled={(disabled && busy == null) || undefined} aria-busy={busy != null || undefined} title={title}>
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          role="radio"
          disabled={disabled || busy != null}
          aria-checked={o.value === value}
          className={o.value === value ? `segment segment-on${o.tone ? " segment-" + o.tone : ""}` : "segment"}
          onClick={() => onChange(o.value)}
        >
          <Busy on={o.value === busy}>{o.label}</Busy>
        </button>
      ))}
    </div>
  );
}

export function ErrorLine({ error }: { error?: string | null }) {
  if (!error) return null;
  return <p className="error-line">{error}</p>;
}
