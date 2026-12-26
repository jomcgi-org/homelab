// An app as a reader writes it: one import, and no other rule for the parts.
import { Foot, Page, State } from "@homelab/design-system-react";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { Work } from "./work.tsx";

createRoot(document.body).render(
  <StrictMode>
    <Page as="main" sheet="D" motion="plotted">
      <State state="review" />
      <Work />
      <Foot facts={[{ name: "Source", value: "The list of runs" }]} />
    </Page>
  </StrictMode>,
);
