# Portal — Design System (v2 "Vision")

Locked direction, approved 2026-12-10.
Source of truth for visuals: Kite file **Portal — Desktop App UX**, page **"v2 — Vision"**
https://kite.new/p/y27mjg9hwe4w3mnp

Reference bar: Linear (density, precision) and Caveman (pure black, hairlines, pixel motif, square signal chips).

---

## Principles

1. **Black canvas, hairlines, no card soup.** Content sits on `#000`. Sections are separated by 1px rules, not boxed. Cards only for floating surfaces (tray, modals).
2. **Every color has exactly one job.** Palette colors are *signals*, never decoration. Always solid, never translucent tints.
3. **Squares, not dots or pills.** Status is a 7px square. Chips are 3px-radius rectangles with black text. The pixel is the brand.
4. **Three type voices.** Condensed display for titles and big numbers, Inter for UI, mono for labels, keys, paths and commands.
5. **White is the primary action.** Primary button = White Base fill, black text. Purple is reserved for Portal itself.
6. **Mosaics mark the important moments.** Pixel-mosaic panels sit only behind: pairing words (purple), `portal run` (sky), onboarding brand pane (purple). The one other use is waiting: a loading state is a small mosaic resolving (see [Loading](#loading)). Nowhere else, and never as decoration.

---

## Color tokens

### Base

| Token | Value | Use |
|---|---|---|
| `--bg` | `#000000` | App canvas (Astral Achievement) |
| `--surface` | `#0A0A0A` | Floating surfaces: tray, modals |
| `--surface-hover` | `#141414` | Active nav item, hovered row |
| `--line` | `#1C1C1C` | Hairline rules, table rows |
| `--line-strong` | `#242424` | Window and modal borders |
| `--control-border` | `#262626` | Ghost buttons, inputs, segmented controls |
| `--text` | `#F8F8F8` | Primary text (White Base) |
| `--text-2` | `#A1A1A1` | Secondary emphasis |
| `--text-3` | `#8F8F8F` | Body secondary, descriptions |
| `--text-4` | `#6B6B6B` | Mono labels |
| `--text-5` | `#5A5A5A` | Icons at rest, kbd hints, masked values |

### Signals (from the Vision palette)

| Token | Value | Name | Meaning (only this) |
|---|---|---|---|
| `--brand` | `#A000FF` | Vision Purple | Portal itself: logo, pairing, worktrees, suggested choice, selection |
| `--brand-text` | `#C266FF` | — | Purple used as text/icon on black (contrast-safe) |
| `--ok` | `#96FF70` | Prospera Grow | Synced, allowed, added |
| `--agent` | `#7EE8FC` | Limitless Sky | Agents, agent sessions, inject-only mode |
| `--warn` | `#FEFF61` | Opportunity Glow | Behind, changed, revoked |
| `--danger` | `#FE8744` | Flame of Success | Conflict, denied, destructive actions |

Rules:
- Signal fills always carry **black text** (`#000`), except `--brand` fills which carry `--text`.
- Signal colors appear as text only for short status words (`3 behind`, `conflict`, `denied`).
- No gradients, no glows, no translucent signal tints (exception: the suggested-option box uses `--brand` border on `#0E0016`).

---

## Typography

| Role | Family | Size / line | Weight | Notes |
|---|---|---|---|---|
| Page title | Archivo Narrow | 48 / 48 | 600 | letter-spacing −0.015em |
| Modal / section title | Archivo Narrow | 30–36 / 1.05 | 600 | |
| Big number | Archivo Narrow | 40 / 40 | 600 | stats strip |
| UI body | Inter | 13 / 18 | 500 (labels), 400 (body) | |
| Description | Inter | 14 / 20 | 400 | `--text-3` |
| Secondary | Inter | 12 / 16 | 400 | `--text-3` |
| Label | Geist Mono | 11 / 14 | 400 | lowercase, `--text-4` |
| Key / path / command | Geist Mono | 12 / 16 | 400–500 | |
| Terminal | Geist Mono | 13 / 22 | 400 | |

Labels are lowercase mono (`machines`, `where it lives`, `applies to`). Section headers pair a numbered chip with an Inter 13/600 title: `[01] Sync map`.

---

## Shape and spacing

- Radii: `3px` chips · `4px` segments, kbd · `6px` buttons, inputs, option boxes · `10px` windows, tray, modals. Status squares: `0`.
- Spacing scale (px): 2, 4, 6, 8, 10, 12, 14, 16, 20, 24, 28, 32, 36.
- Window content padding: 28. Modal padding: 24. Sidebar: 220 wide, padding 14/10.
- Rows: table 50–54, list 40–46, nav 30 (6px/10px padding).
- Shadows: floating surfaces only, `0 24px 48px rgba(0,0,0,.6)`.

---

## Components

- **Status square:** 7px (lists), 14px (sync map cells). Empty = 1px `#333`/`#444` outline.
- **Chip:** Geist Mono 11/500, padding 2×6, radius 3, signal fill + black text. Numbered section chips: `01`, `02`.
- **Button primary:** `--text` fill, black text, Inter 13/500, padding 7×12, radius 6, optional 14px icon. While its action runs it keeps its width and shows pixels (`busy`).
- **Button ghost:** transparent, 1px `--control-border`, `--text`.
- **Destructive inline action:** text only in `--danger` (e.g. `Revoke`).
- **Segmented control:** 1px `--control-border` wrapper, radius 6, padding 2; active segment = signal fill + black text.
- **Checkbox:** 16px, radius 3; checked = `--text` fill with black check; unchecked = 1px `#3A3A3A`.
- **Radio:** 14px circle, 1px `#444`; selected = `--brand` ring with `--brand-text` dot.
- **Tabs:** Inter 13/500, inactive `--text-4`, active `--text` + 1px `--text` underline, mono count.
- **Stats strip:** top and bottom hairline, cells split by vertical hairlines; mono label → big number → secondary line.
- **Sync map:** projects × machines grid of 14px squares with mono annotations (`3 behind`).
- **Logo:** 5×5 pixel ring in `--brand` with a `--text` center pixel.
- **Icons:** Lucide, 13–15px, stroke `--text-5` at rest, `--text` when active.
- **Window chrome:** 38px bar, traffic lights in `#2C2C2C` (quiet).

---

## Loading

One idea: **a mosaic resolving**. Pixels change shade a tick at a time, in a scattered order. Nothing spins, slides smoothly, fades or glows. The pieces are in `ui/src/loaders.tsx`.

| Piece | Use it when | Looks like |
|---|---|---|
| `Button busy` | A button's action is running | 3×3 pixels and a short label (`Removing…`), in the exact width of the button. If the label doesn't fit, only the pixels show |
| `Busy` | The same for a link, chip, segment or checkbox | Pixels in place of the words, in their width |
| `Working` | A row is being changed and has room to say so | Pixels and a mono label (`giving it the key…`) |
| `PortalLoader` | The window, or a whole screen whose shape isn't known | The logo ring resolving around its white center. Sizes are multiples of 5 |
| `Skeleton` + `Bone` | Data is on its way and its shape is known | Grey pixel blocks where the values go. Titles, labels and rules are real, not bones |
| `Progress` | A job of more than a few seconds: a key change, an import, a download | A bar of 4px cells whose front edge thins out. With a `value` it fills; without one a block crosses it. `rows={1}` along a dialog's foot (`ModalFoot`) |
| `Waiting` | It's someone else's turn: another machine, a person, the daemon | A hollow status square whose center blinks slowly. Quiet, because nothing is working |

**Choosing.** Mark what was pressed, not the whole screen. Controls that can't be used meanwhile dim; the one that is working doesn't. Say who is waited for when it isn't Portal. Keep a control busy until the result is on screen, not only until the request returned.

**Never over data.** A skeleton is only for a first load. Background syncs and refreshes keep what is on screen and show nothing. If the daemon stops answering, the screens stay for 10 seconds with `reconnecting to Portal…` in the sidebar, then the "not running" screen takes over.

**Timing.** Nothing shows for the first 160 ms; what did show stays at least 480 ms, so nothing flashes. That is `usePending`, and `--px-delay` for dimming in CSS. Ticks: pixels 100 ms, logo ring 80 ms, waiting 2.4 s a blink.

**Colour.** Purple only when Portal itself is the subject: opening, starting, updating (`tone="brand"`). Work on the user's things is white or grey. Pixels inside a control take its text colour. Waiting is grey. Signal colours never mean "loading".

**Motion.** CSS only: `steps()` on `transform`, `opacity` or a whole number of cells, so it costs next to nothing and keeps going while React works. With reduced motion everything stands still and still reads as loading: the pixels become a row like an ellipsis, the ring stays half resolved, bones keep their texture, a bar with no value rests in the middle.

**Accessibility.** Each state is a `role="status"` with words, visible or for screen readers; the pixels are `aria-hidden`. A busy button is `aria-busy` and `aria-disabled` and keeps its focus.

**No layout shift.** A skeleton has the row heights of what it stands for. Only the number of rows can differ.

---

## Screens (v2)

Tray menu · Fleet · Project detail · Add machine (pairing) · VPS terminal · Onboarding import · Conflict resolve · Agent access.
Built in code on these tokens, without a Kite frame yet: Teams, Settings, a project's environments.
Not yet designed: web dashboard.

**Teams** (built 2026-12-16): the list is a table (team, people, projects) under tabs that keep people, service machines and restricted environments one click away; a team's page follows the Settings pattern, `01 People` and `02 Projects and environments`, with *Invite* as the one primary button. Environments are always shown as tags, followed by "only" when the rest is left out. Work that isn't finished is a `--warn` line under the project it concerns, never a toast. Every dialog that takes access away says who loses what before, and which keys to change after.

**Settings** (built 2026-12-15) follows the page pattern: title and description, then numbered sections (`01 This machine`, `02 Account`, `03 Updates`, `04 Background`, `05 Folders`, `06 Something wrong?`). Each section is a list of 50px rows split by hairlines: a 150px mono label, the value with a secondary note, and the control on the right (segmented, checkbox, ghost button, or a text-only destructive link). A command the app can't run for you sits in a command box under its row. Updates never names a release without a button that installs it or a sentence that says why not. An install shows its step and percentage beside the version.
