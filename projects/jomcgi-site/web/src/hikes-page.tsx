import { Button } from "@astryxdesign/core/Button";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { Heading } from "@astryxdesign/core/Heading";
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type ComponentType,
} from "react";
import { Shell } from "./Shell";
import { forecastStatus, snapshotStatus } from "../../data/hikes-freshness.mjs";
import "./hikes.css";

// Hydrate the exact inert summary HTML filled by the deploy-time snapshot.
export const PUBLISHED_PLACEHOLDER =
  "<!--hikes-summary:start--><p>Explore Scottish hill walks by duration, distance, ascent and weather window.</p><!--hikes-summary:end-->";

const importPlanner = () => import("./hikes/planner");

export function HikesPage({
  published = PUBLISHED_PLACEHOLDER,
  loadPlanner = importPlanner,
}: { published?: string; loadPlanner?: typeof importPlanner } = {}) {
  const summary = useRef<HTMLDivElement>(null);
  const [Planner, setPlanner] = useState<ComponentType | null>(null);
  const [publishedOpen, setPublishedOpen] = useState(true);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState(false);
  const explore = useCallback(async () => {
    setLoading(true);
    setError(false);
    try {
      const module = await loadPlanner();
      setPublishedOpen(false);
      setPlanner(() => module.HikesPlanner);
    } catch {
      setError(true);
    } finally {
      setLoading(false);
    }
  }, [loadPlanner]);
  // The planner loads on arrival; the published walks show until it does.
  useEffect(() => {
    void explore();
  }, [explore]);
  useEffect(() => {
    const tick = () => {
      const snapshot = summary.current?.querySelector<HTMLElement>(
        "[data-snapshot-freshness]",
      );
      if (snapshot)
        snapshot.textContent = snapshotStatus(
          snapshot.dataset.generatedAt ?? null,
          Date.now(),
        );
      summary.current
        ?.querySelectorAll<HTMLElement>("[data-forecast-freshness]")
        .forEach((status) => {
          status.textContent = forecastStatus(
            status.dataset.fetchedAt ?? null,
            status.dataset.latestFetchedAt ?? null,
            Date.now(),
          );
        });
    };
    tick();
    const timer = setInterval(tick, 60_000);
    return () => clearInterval(timer);
  }, []);
  return (
    <Shell current="/hikes">
      <div className="hikes-page">
        <header>
          <Heading level={1}>
            Hike planner, Scotland walks by weather window
          </Heading>
          <p className="commentary">
            Scottish hill walks filtered by duration, distance, and ascent, with
            the days the weather allows.
          </p>
        </header>
        {error && (
          <p role="status">
            Couldn’t load the planner. The published walks are below.{" "}
            <Button
              label="Retry planner"
              onClick={explore}
              isDisabled={loading}
            />
          </p>
        )}
        {Planner && <Planner />}
        <Collapsible
          trigger="Published walks"
          isOpen={publishedOpen}
          onOpenChange={setPublishedOpen}
        >
          <div
            id="hikes-published"
            ref={summary}
            dangerouslySetInnerHTML={{ __html: published }}
          />
        </Collapsible>
        <p className="hikes-credits">
          Walks: <a href="https://www.walkhighlands.co.uk/">WalkHighlands</a>.
          Map:{" "}
          <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a> /{" "}
          <a href="https://openfreemap.org/">OpenFreeMap</a>. Weather:{" "}
          <a href="https://www.met.no/">MET Norway</a> (
          <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>).
          Climatology: <a href="https://climate.copernicus.eu/">Copernicus</a>.
        </p>
      </div>
    </Shell>
  );
}
