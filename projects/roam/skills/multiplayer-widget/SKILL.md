---
name: multiplayer-widget
description: Build phone-first, house-styled (docs/visuals.md Jasper theme), live multiplayer HTML widgets using Pi Roam's pi.state, pi.presence, and pi.send APIs under strict connect-src 'none' CSP.
---

# Multiplayer HTML Widget Skill

Use this skill whenever creating or redesigning an interactive HTML widget in Pi Roam.

## 1. Strict sandbox and phone-first layout

- Every widget runs in a sandboxed iframe with `connect-src 'none'`. Put all HTML, CSS, and JS inline. Never fetch external CDNs, scripts, fonts, or APIs (only optional pinned assets under `https://artifact.jomcgi.dev/_lib/` when available).
- Design for `360–390px` portrait phone screens first, expanding cleanly on desktop. Zero horizontal scrolling; fluid containers (`width: 100%`), responsive `<svg viewBox="...">`, `>= 12px` text everywhere (`>= 14px` body), `44px` minimum touch targets on mobile buttons.

## 2. Homelab house CSS tokens (`docs/visuals.md`)

Always define `:root` CSS custom properties so the widget switches cleanly between light and dark mode and can be redesigned or re-themed in one small edit:

```css
:root {
  color-scheme: light dark;
  --ground: #fbfbfa;
  --surface: #ffffff;
  --ink: #16161a;
  --muted: #63636b;
  --target: #86868c;
  --axis: #c2c1bf;
  --hairline: #e4e4e0;
  --good: #24613e;
  --bad: #ad2424;
  --warn: #904218;
  /* Jasper (default house colourway) — data marks only */
  --focal: #f85d2e;
  --comparison: #3767cb;
  --third: #2f938a;
}
@media (prefers-color-scheme: dark) {
  :root {
    --ground: #101012;
    --surface: #17171a;
    --ink: #ededf0;
    --muted: #a3a3ab;
    --target: #7c7c84;
    --axis: #525359;
    --hairline: #2a2a2f;
    --good: #8dd5a6;
    --bad: #ff9999;
    --warn: #efb68f;
    --focal: #f99073;
    --comparison: #5a89e6;
    --third: #39b7ac;
  }
}
```

Other approved house colourways (only when asked to switch):
- **Peach:** Focal `#f85c31` / `#f99175`, Comparison `#2c82e1` / `#62a4f4`, Third `#9148ac` / `#af6cc9`
- **Russet:** Focal `#f75c43` / `#f98f7c`, Comparison `#7355c3` / `#9078de`, Third `#2d938d` / `#3ab7af`
- **Eosine:** Focal `#f7577d` / `#f98b9e`, Comparison `#3269cd` / `#568ae6`, Third `#b759b3` / `#d47dcf`

Design rules:
- **Ink interface:** Buttons, tabs, inputs, links, and active states use `--ink` / `--hairline` / weight / underlines—never colourway hues on UI chrome.
- **No decorative chrome:** Hairline borders (`1px solid var(--hairline)`), `6px` radius on controls, `10px` on containers, zero box-shadows, gradients, or glow halos.
- **Data storytelling:** Title with one tight claim (`8–14` words). Label series directly beside marks instead of legends. Start bars at zero. Use `font-variant-numeric: tabular-nums` on numbers.

## 3. Live multiplayer state (`pi.state`, `pi.presence`, `pi.send`)

- **Shared durable state (`pi.state`):**
  - Read via `pi.state.watch((state, { pending }) => render(state, pending))` (called immediately and on every update from any participant or agent).
  - Mutate via `await pi.state.change((draft) => { draft["item:" + id] = value; })`.
  - **Conflict-free keys:** Keep collections flat (`draft["vote:" + id] = ...`) or initialize a nested map once from the agent using `change_state` (`["s", ["votes"], {}]`) right after `make`. Never run `draft.votes ??= {}` inside a frame change, and never mutate shared arrays by index.
  - Keep per-person UI state (active filter, scroll position, draft text) in local JS variables—not in `pi.state`.
- **Live presence (`pi.presence`):**
  - `pi.presence.watch((people) => ...)` receives `{ frame, name, person, me, since, visible, value }`.
  - `pi.presence.set(value)` broadcasts ephemeral live state (selected item, cursor, typing/ready status; JSON `<= 4 KB`, cleared with `null`).
- **Agent actions (`pi.send`):**
  - `await pi.send({ action, ... })` delivers a structured JSON message back to the session's main agent as the clicking person. Disable buttons briefly while sending and show subtle ink confirmation.

## 4. Publishing and fluid redesign

1. Create the widget with `make`, initialize any shared state containers with `change_state`, then immediately call `open({ thing: widget })` so it appears beside the transcript.
2. When redesigning, use `edit` for targeted visual/layout adjustments or `write` for full structural reshapes. Existing `pi.state` survives across versions—keep reading existing keys so no participant's work is lost.
