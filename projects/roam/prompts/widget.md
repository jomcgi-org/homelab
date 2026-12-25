---
description: Build a phone-first, house-styled, live multiplayer HTML widget
argument-hint: <what the widget should do>
---
Build and immediately open a self-contained Survey HTML widget (`connect-src 'none'`, `390px` phone-first) using the `:root` Survey CSS block and exact `window.pi` API from `AGENTS.md`:
- Copy the `:root` Survey CSS block verbatim; read every colour and font with `var()`. No raw hex colours, no gradients, no drop shadows, no rounded card frames, no pill badges, and no decorative emojis.
- Use `var(--ground)` page ground, `1px solid var(--hairline)` section dividers, `2px` corners, monochrome ink controls (`var(--action)` / `var(--on-action)`), and `44px` minimum touch targets.
- Wire `pi.state.watch` / `pi.state.change` with flat keys (`item:<id>`, `vote:<id>:<person>`—never `draft.x ??= {}`), `pi.presence.watch` / `pi.presence.set`, and `pi.send` with zero runtime errors, then open the widget beside the transcript.

Goal: ${ARGUMENTS:-a clean interactive multiplayer workspace widget tailored to our conversation}
