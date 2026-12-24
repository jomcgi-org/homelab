---
description: Spin up a multiplayer interactive decision or planning board
argument-hint: <topic or goal>
---
Use the `multiplayer-widget` skill to create and immediately open a collaborative multiplayer board widget for multiple people and AI to use together in real time:
- Store items, votes, and status under flat conflict-free `pi.state` keys (e.g. `item:<id>`, `vote:<id>:<person>`).
- Show live participants and what each person is focused on using `pi.presence`.
- Include an ink button wired to `pi.send` to ask the AI to synthesize, critique, or reshape the board.
- Follow the homelab house visual language (light/dark grounds, ink controls, Jasper focal accent, `390px` mobile-first, zero shadows/gradients).

Topic: ${ARGUMENTS:-collaborative planning and live decision board}
