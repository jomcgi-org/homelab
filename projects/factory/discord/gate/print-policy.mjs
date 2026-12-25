// Runs in the build: writes the policy header of the edge for the image.
import { readFileSync } from "node:fs";
import { artifactPolicy } from "../../../shared/design-system/check/policy.mjs";

const EDGE_VALUES = new URL(
  "../../../home-cluster/platform/edge/chart/values.yaml",
  import.meta.url,
);
process.stdout.write(artifactPolicy(readFileSync(EDGE_VALUES, "utf8")));
