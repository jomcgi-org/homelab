import { useEffect, useRef, useState } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Shell } from "./Shell";
import { onLeaderboardIntent } from "./leaderboard-intent";
import "./leaderboard.css";

// Vite removes the SSR branch from the browser bundle. Both data and chart
// code are loaded on intent; the initial client render preserves the HTML.
const serverHTML = import.meta.env.SSR
  ? (await import("./leaderboard-static")).html
  : undefined;

type Load = Parameters<typeof onLeaderboardIntent>[1];

export function LlmLeaderboardPage({ load }: { load?: Load } = {}) {
  const host = useRef<HTMLDivElement>(null);
  const [html] = useState(
    () =>
      serverHTML ??
      document.getElementById("leaderboard-report")?.innerHTML ??
      "",
  );
  const [failed, setFailed] = useState(false);
  useEffect(() => onLeaderboardIntent(host.current!, load, setFailed), [load]);
  return (
    <Shell current="/llm-leaderboard">
      <div
        id="leaderboard-report"
        ref={host}
        dangerouslySetInnerHTML={{ __html: html }}
      />
      <div role="status" className="lb-notice">
        {failed && (
          <Banner
            status="error"
            title="The controls could not load. Reload the page to retry."
          />
        )}
      </div>
    </Shell>
  );
}
