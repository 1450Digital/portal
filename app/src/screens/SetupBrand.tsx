import { Chip, Logo, Mosaic } from "@portal/ui";

/** The pane beside first-time setup: where you are in it. */
export function SetupBrand({ step, joining }: { step: 1 | 2; joining?: boolean }) {
  const steps = [joining ? "Join your account" : "Create your account", "Import what's on this Mac", "Add your other machines"];
  return (
    <aside className="onboarding-brand">
      <div className="onboarding-mosaic">
        <Mosaic width={360} height={320} cell={40} palette="brand" seed={11} fade={0.2} />
        <div className="onboarding-logo">
          <Logo />
          <span style={{ fontWeight: 600 }}>Portal</span>
        </div>
      </div>
      <div className="onboarding-pitch">
        <h1 className="p-title" style={{ fontSize: 36, lineHeight: "40px" }}>
          Your dev environment, on every machine.
        </h1>
        <ol className="onboarding-steps">
          {steps.map((s, i) => (
            <li key={s} className={i + 1 < step ? "done" : i + 1 > step ? "todo" : undefined}>
              <Chip tone={i + 1 < step ? "ok" : i + 1 > step ? "empty" : "brand"}>{`0${i + 1}`}</Chip>
              <span>{s}</span>
            </li>
          ))}
        </ol>
      </div>
    </aside>
  );
}
