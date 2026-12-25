---
description: Spin up a multiplayer interactive decision or planning board
argument-hint: <topic or goal>
---
Create and immediately open a collaborative multiplayer board widget (`connect-src 'none'`, `390px` phone-first) using the `:root` Survey CSS block and exact `window.pi` API from `AGENTS.md`:
- Copy the `:root` Survey CSS block verbatim; use `var(--ground)`, `1px solid var(--hairline)` dividers, `2px` corners, ink buttons (`var(--action)` / `var(--on-action)`), and `44px` touch targets. No gradients, no drop shadows, no pill badges, and no decorative emojis.
- Store items, votes, and status under flat conflict-free `pi.state` keys (`item:<id>`, `vote:<id>:<person>`—never `draft.x ??= {}` or array index mutation).
- Show live participants and focus using `pi.presence.watch` / `pi.presence.set`.
- Include an ink button wired to `pi.send` to ask the AI to synthesize, critique, or reshape the board.

Topic: ${ARGUMENTS:-collaborative planning and live decision board}
