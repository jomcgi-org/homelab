/**
 * Reads `artifacts.contentSecurityPolicy` from the text of the edge chart's
 * values file. The value is one double-quoted line, so this needs no YAML
 * package. It throws when the file no longer has that shape.
 */
export function artifactPolicy(values) {
  const lines = values.split("\n");
  const start = lines.indexOf("artifacts:");
  const next = lines.findIndex((line, i) => i > start && /^[^\s#]/.test(line));
  const found = lines
    .slice(start + 1, next < 0 ? undefined : next)
    .map((line) => /^ {2}contentSecurityPolicy: (".*")\s*$/.exec(line)?.[1])
    .filter(Boolean);
  if (start < 0 || found.length !== 1)
    throw new Error(
      `expected one quoted artifacts.contentSecurityPolicy, found ${found.length}`,
    );
  return JSON.parse(found[0]);
}
