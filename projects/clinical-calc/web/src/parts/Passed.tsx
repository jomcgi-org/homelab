import { createContext, useContext } from "react";
import { Status } from "./Status";

/** False when the running engine is not the one that the build checked. */
export const VerifiedBuild = createContext(true);

/** The result of a check. A pass counts only for the engine that it checked. */
export function Passed({ passed }: { passed: boolean }) {
  const verified = useContext(VerifiedBuild);
  if (!passed) return <Status kind="bad">Failed</Status>;
  return verified ? (
    <Status kind="good">Passed</Status>
  ) : (
    <Status kind="warn">Passed for another build</Status>
  );
}
