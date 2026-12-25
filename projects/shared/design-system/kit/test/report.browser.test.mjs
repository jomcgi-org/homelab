import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";

test("the report shows its heading in the serif face of the kit", async () => {
  const page = await openPage("report-text.html", { width: 390 });
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("DOM.enable");
  await cdp.send("CSS.enable");
  const { root } = await cdp.send("DOM.getDocument");
  const { nodeId } = await cdp.send("DOM.querySelector", {
    nodeId: root.nodeId,
    selector: "h1",
  });
  // The fonts that drew the text, and not the ones that the style asks for.
  const { fonts } = await cdp.send("CSS.getPlatformFontsForNode", { nodeId });
  assert.equal(fonts.length, 1);
  assert.match(fonts[0].familyName, /^Source Serif 4/);
  assert.ok(fonts[0].isCustomFont);
});

test("the report has no fault", async () => {
  assert.deepEqual(await faultsOf("report-text.html"), []);
});
