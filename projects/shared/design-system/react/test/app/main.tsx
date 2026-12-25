// An app as a reader writes it: one import, and no other rule for the parts.
import { Foot, State } from "@homelab/design-system-react";
import { createRoot } from "react-dom/client";

createRoot(document.body).render(
  <main>
    <State state="review" />
    <Foot facts={[{ name: "Source", value: "The list of runs" }]} />
  </main>,
);
