import type { Catalog, VerificationBundle } from "./wasm/types";
import raw from "./generated/verification-bundle.json";

/** What the build ran and read. Only the two documentation views load it. */
export const bundle: VerificationBundle = raw;

/** JSON text that does not depend on the order of the keys. */
const canonical = (value: unknown) =>
  JSON.stringify(value, (_, item: unknown) =>
    item !== null && typeof item === "object" && !Array.isArray(item)
      ? Object.fromEntries(
          Object.entries(item).sort(([a], [b]) => (a < b ? -1 : 1)),
        )
      : item,
  );

/**
 * Reports whether the running engine has the catalogue that the build verified:
 * the versions, the limits, the strengths, the warnings and the schemas.
 */
export const isVerified = (catalog: Catalog) =>
  canonical(catalog) === canonical(bundle.catalog);
