import { Check, Copy, Minus } from "lucide-react";
import { type ReactNode, useState } from "react";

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
  tone?: "danger";
  onNote?: () => void;
}) {
  return (
    <div className="stat">
      <span className="p-label">{label}</span>
      <span className="p-num" style={tone === "danger" ? { color: "var(--danger)" } : undefined}>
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
  onChange,
  label,
}: {
  checked: boolean;
  mixed?: boolean;
  disabled?: boolean;
  onChange: (v: boolean) => void;
  label: string;
}) {
  return (
    <button
      role="checkbox"
      aria-checked={mixed ? "mixed" : checked}
      aria-label={label}
      disabled={disabled}
      className={checked || mixed ? "checkbox checkbox-on" : "checkbox"}
      onClick={() => onChange(!checked)}
    >
      {mixed ? <Minus size={11} strokeWidth={3} /> : checked ? <Check size={11} strokeWidth={3} /> : null}
    </button>
  );
}

export function Segmented<T extends string>({
  value,
  options,
  onChange,
  disabled,
  title,
  label,
}: {
  value: T;
  options: { value: T; label: string; tone?: "agent" }[];
  onChange: (v: T) => void;
  disabled?: boolean;
  title?: string;
  label?: string;
}) {
  return (
    <div className="segmented" role="radiogroup" aria-label={label} aria-disabled={disabled || undefined} title={title}>
      {options.map((o) => (
        <button
          key={o.value}
          role="radio"
          disabled={disabled}
          aria-checked={o.value === value}
          className={o.value === value ? `segment segment-on${o.tone ? " segment-" + o.tone : ""}` : "segment"}
          onClick={() => onChange(o.value)}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}

export function ErrorLine({ error }: { error?: string | null }) {
  if (!error) return null;
  return <p className="error-line">{error}</p>;
}
