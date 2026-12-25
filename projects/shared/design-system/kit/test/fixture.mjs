// The text of a page that holds only the given parts in one section.
import { KIT_CSS } from "./rules.mjs";

export const pageOf = (body) =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Parts</title><link rel="stylesheet" href="${KIT_CSS}"></head><body><main class="page"><section class="section"><div class="section-body">${body}</div></section></main></body></html>`;
