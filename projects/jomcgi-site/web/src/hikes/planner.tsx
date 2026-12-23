import { Button } from "@astryxdesign/core/Button";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { NumberInput } from "@astryxdesign/core/NumberInput";
import { ToggleButton } from "@astryxdesign/core/ToggleButton";
import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ComponentType,
} from "react";
import { loadWalks, REFRESH_MS, type Snapshot } from "./data";
import {
  DEFAULT_FILTERS,
  filterWalks,
  LIMITS,
  LOCATIONS,
  readFilters,
  writeFilters,
  type Center,
  type Filters,
} from "./filters";
import {
  cutoff,
  dayLabel,
  isViable,
  ukDay,
  upcomingDays,
  viableDays,
} from "./viability";
import type { HikesMapProps } from "./map";
import {
  FORECAST_ON_SCHEDULE,
  forecastStatus,
  SNAPSHOT_ON_SCHEDULE,
  snapshotStatus,
} from "../../../data/hikes-freshness.mjs";

// The machine-readable value stays in `dateTime`; the reader sees UK time.
const ukStamp = new Intl.DateTimeFormat("en-GB", {
  timeZone: "Europe/London",
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
});
const timestamp = (value: string | null) =>
  value && Number.isFinite(Date.parse(value)) ? (
    <time dateTime={value}>{ukStamp.format(Date.parse(value))}</time>
  ) : (
    "unknown time"
  );
const count = new Intl.NumberFormat("en-GB");
const ukTime = new Intl.DateTimeFormat("en-GB", {
  timeZone: "Europe/London",
  hour: "2-digit",
  minute: "2-digit",
});

const places = [
  { value: "", label: "Anywhere" },
  { value: "__me__", label: "My location" },
  ...LOCATIONS.map(({ key, label }) => ({ value: key, label })),
];

// A walk of twenty minutes is 0.3333333333333333 h in the data.
const hoursFormat = new Intl.NumberFormat("en-GB", {
  maximumFractionDigits: 2,
});

export function HikesPlanner() {
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [error, setError] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [now, setNow] = useState(Date.now);
  const [filters, setFilters] = useState(() =>
    readFilters(new URLSearchParams(window.location.search)),
  );
  const [historyRevision, setHistoryRevision] = useState(0);
  const [coords, setCoords] = useState<Center | null>(null);
  const [geoError, setGeoError] = useState("");
  const [MapView, setMapView] = useState<ComponentType<HikesMapProps> | null>(
    null,
  );
  const [mapLoading, setMapLoading] = useState(false);
  const [mapError, setMapError] = useState(false);
  const card = useRef<HTMLElement>(null);
  // The card takes the focus when the reader chose its walk, or came with a link
  // to it, and did nothing else since. A limit, a location or a new forecast can
  // bring a card back too. The reader then stays where they are.
  const takesFocus = useRef(true);
  const geoRequest = useRef(0);

  useEffect(() => {
    const abort = new AbortController();
    async function refresh() {
      try {
        const next = await loadWalks(abort.signal);
        if (!abort.signal.aborted) {
          setSnapshot(next);
          setNow(Date.now());
          setError(false);
        }
      } catch {
        if (!abort.signal.aborted) setError(true);
      }
    }
    void refresh();
    const timer = setInterval(refresh, REFRESH_MS);
    return () => {
      abort.abort();
      clearInterval(timer);
    };
  }, [attempt]);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60_000);
    const visible = () => {
      if (!document.hidden) setNow(Date.now());
    };
    document.addEventListener("visibilitychange", visible);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", visible);
    };
  }, []);
  useEffect(() => {
    const url = new URL(window.location.href);
    writeFilters(url.searchParams, filters);
    window.history.replaceState(null, "", url);
  }, [filters]);
  useEffect(() => {
    const restore = () => {
      setHistoryRevision((revision) => revision + 1);
      setFilters(readFilters(new URLSearchParams(window.location.search)));
    };
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, []);
  useEffect(() => {
    const request = ++geoRequest.current;
    setCoords(null);
    if (filters.near !== "__me__") return;
    setGeoError("");
    const fail = (message: string) => {
      if (geoRequest.current !== request) return;
      setGeoError(message);
      setFilters((previous) => ({ ...previous, near: "" }));
    };
    if (!navigator.geolocation) {
      fail("Geolocation not available. Showing Anywhere.");
      return;
    }
    navigator.geolocation.getCurrentPosition(
      (position) => {
        if (geoRequest.current === request)
          setCoords({
            lat: position.coords.latitude,
            lon: position.coords.longitude,
          });
      },
      () => {
        fail("Location permission denied or unavailable. Showing Anywhere.");
      },
      { timeout: 15_000, maximumAge: 300_000 },
    );
    return () => {
      geoRequest.current++;
    };
  }, [filters.near]);

  const walks = useMemo(
    () =>
      (snapshot?.walks ?? []).map((walk) => ({
        ...walk,
        viable_days: viableDays(walk.hours, walk.duration_h, now),
      })),
    [snapshot, now],
  );
  const covered = new Set(walks.flatMap((walk) => walk.viable_days));
  const days = upcomingDays(now).filter((day) => covered.has(day));
  // A day without a button has no walk, so it filters nothing.
  const dayGone =
    snapshot !== null && filters.day !== "" && !days.includes(filters.day);
  const activeDay = dayGone ? "" : filters.day;
  const center =
    filters.near === "__me__"
      ? coords
      : (LOCATIONS.find((l) => l.key === filters.near) ?? null);
  const locationPending = filters.near === "__me__" && !coords;
  const filtered = useMemo(
    () =>
      locationPending
        ? []
        : filterWalks(walks, { ...filters, day: activeDay }, center),
    [walks, filters, activeDay, center, locationPending],
  );
  const selected = filtered.find((walk) => walk.id === filters.walk);
  // The page says why the list has no walk that the reader chose. An empty list
  // has its own message, and that covers every walk.
  const chosen = walks.find((walk) => walk.id === filters.walk);
  const hidden =
    !filters.walk || selected || !filtered.length
      ? ""
      : !chosen
        ? "This forecast does not cover the chosen walk."
        : chosen.viable_days.length
          ? `${chosen.name} does not match these filters.`
          : `${chosen.name} has no weather window in this forecast.`;
  const forecastAge = (fetchedAt: string | null) => (
    <span>
      Forecast fetched: {timestamp(fetchedAt)} ·{" "}
      {forecastStatus(fetchedAt, snapshot?.fetchedAt ?? null, now)}
    </span>
  );
  // A walk whose forecast is on schedule needs no line of its own; one that
  // is stale, retained or of unknown age says so beside its name.
  const forecastNote = (fetchedAt: string | null) =>
    forecastStatus(fetchedAt, snapshot?.fetchedAt ?? null, now) ===
    FORECAST_ON_SCHEDULE
      ? null
      : forecastAge(fetchedAt);
  const dataStatuses = snapshot
    ? [
        forecastStatus(snapshot.asOf, null, now),
        snapshotStatus(snapshot.generatedAt, now),
      ]
    : [];
  const dataWarnings = dataStatuses.filter(
    (status) =>
      status !== FORECAST_ON_SCHEDULE && status !== SNAPSHOT_ON_SCHEDULE,
  );
  const today = ukDay(now / 1000);
  const viableToday = walks.filter((walk) =>
    walk.viable_days.includes(today),
  ).length;
  const set = (key: keyof Filters, value: string) => {
    takesFocus.current = key === "walk";
    setFilters((previous) => ({ ...previous, [key]: value }));
  };
  const select = (id: string) => {
    if (id === selected?.id) card.current?.focus();
    else set("walk", id);
  };
  const ready = snapshot !== null && !locationPending;
  useLayoutEffect(() => {
    if (ready && takesFocus.current) card.current?.focus();
  }, [ready, filters.walk]);
  async function showMap() {
    setMapLoading(true);
    setMapError(false);
    try {
      const module = await import("./map");
      setMapView(() => module.HikesMap);
    } catch {
      setMapError(true);
    } finally {
      setMapLoading(false);
    }
  }
  // The map loads as soon as there are walks to draw.
  const haveWalks = snapshot !== null;
  useEffect(() => {
    if (haveWalks) void showMap();
  }, [haveWalks]);
  return (
    <section aria-label="Walk planner">
      {snapshot ? (
        <p role="status" className="hikes-summary">
          {count.format(filtered.length)}{" "}
          {filtered.length === 1 ? "walk" : "walks"}
          {filtered.length !== walks.length &&
            ` of ${count.format(walks.length)}`}{" "}
          · {count.format(viableToday)} viable today · updated{" "}
          {timestamp(snapshot.asOf)}
        </p>
      ) : (
        !error && <p role="status">Loading walks…</p>
      )}
      {dataWarnings.length > 0 && (
        <p role="alert" className="hikes-warning">
          {dataWarnings.join(" · ")}
        </p>
      )}
      {error && (
        <p role="status">
          Couldn’t refresh walks.{" "}
          {snapshot
            ? "Showing the last loaded data."
            : "The published walks remain below."}{" "}
          <Button label="Retry data" onClick={() => setAttempt((n) => n + 1)} />
        </p>
      )}
      <div className="hikes-controls">
        <Collapsible
          defaultIsOpen={false}
          trigger={`Near · ${places.find((place) => place.value === filters.near)?.label}`}
        >
          <div className="hikes-days" role="group" aria-label="Near">
            {places.map(({ value, label }) => (
              <ToggleButton
                key={value}
                label={label}
                isPressed={filters.near === value}
                onPressedChange={() => {
                  setGeoError("");
                  set("near", value);
                }}
              />
            ))}
          </div>
        </Collapsible>
        {geoError && <p role="alert">{geoError}</p>}
        <div
          className="hikes-days"
          role="group"
          aria-label="Filter by viable day"
        >
          {["", ...days].map((day) => (
            <ToggleButton
              key={day}
              label={day ? dayLabel(day) : "Any day"}
              isPressed={activeDay === day}
              onPressedChange={() => set("day", activeDay === day ? "" : day)}
            />
          ))}
        </div>
        <Collapsible defaultIsOpen={false} trigger="Limits">
          <div className="hikes-limits" key={historyRevision}>
            {LIMITS.map(([key, label, step]) => (
              <div
                key={key}
                onChange={(event) => {
                  // The URL records the edit before NumberInput commits on blur.
                  const target = event.target;
                  if (target instanceof HTMLInputElement) {
                    const raw = target.value;
                    const numeric = /^-?(?:\d+|\d*\.\d+)(?:e[+-]?\d+)?$/i.test(
                      raw,
                    );
                    set(
                      key,
                      numeric && Number.isFinite(Number(raw)) ? raw : "",
                    );
                  }
                }}
              >
                <NumberInput
                  label={label}
                  // Keep a typed negative value on commit, as the native input did.
                  min={Math.min(0, Number(filters[key]))}
                  step={Number(step)}
                  hasNumberSteppers
                  value={filters[key] === "" ? null : Number(filters[key])}
                  onChange={(value) => {
                    // An upward step from below the native minimum lands on zero.
                    const previous = Number(filters[key]);
                    set(
                      key,
                      String(previous < 0 && value > previous ? 0 : value),
                    );
                  }}
                />
              </div>
            ))}
          </div>
        </Collapsible>
        <Button
          label="Reset"
          onClick={() => {
            setGeoError("");
            setFilters({ ...DEFAULT_FILTERS });
          }}
        />
      </div>
      {/* Why the list, a walk or a day is missing. The region is there before
       * its words: a screen reader speaks only its changes. */}
      <div role="status">
        {locationPending && <p>Finding your location…</p>}
        {snapshot && !locationPending && !filtered.length && (
          <p>
            {covered.size
              ? "No walks match these filters. Reset the limits to see them all."
              : "No walk has a weather window left in this forecast. Check back after the next forecast refresh."}
          </p>
        )}
        {hidden && <p>{hidden}</p>}
        {dayGone && covered.size > 0 && !locationPending && (
          // A link can hold a day of an earlier year.
          <p>
            {`This forecast has no weather window for ${dayLabel(filters.day)} ${filters.day.slice(0, 4)}. The list shows any day.`}
          </p>
        )}
      </div>
      {snapshot && !MapView && !mapError && (
        // The map loads with the walks. This holds its place until then.
        <div className="hikes-map-pending" aria-hidden="true" />
      )}
      {mapError && (
        <p role="status">
          Couldn’t load the map. Choose a walk from the list.{" "}
          <Button label="Retry map" onClick={showMap} isDisabled={mapLoading} />
        </p>
      )}
      {MapView && (
        <MapView
          walks={filtered}
          corpus={walks}
          selectedId={selected?.id ?? ""}
          onSelect={select}
        />
      )}
      {selected && (
        <aside
          className="hikes-card"
          aria-label={selected.name}
          tabIndex={-1}
          ref={card}
          onKeyDown={(e) => {
            if (e.key === "Escape") set("walk", "");
          }}
        >
          <header>
            <h2>
              <a href={selected.url}>{selected.name} ↗</a>
            </h2>
            <Button label="Close walk card" onClick={() => set("walk", "")} />
          </header>
          <p>
            {selected.distance_km} km · {selected.ascent_m} m ascent ·{" "}
            {hoursFormat.format(selected.duration_h)} h
          </p>
          <p>{forecastAge(selected.forecast_fetched_at)}</p>
          {(activeDay ? [activeDay] : selected.viable_days).map((day) => (
            <div
              className="hikes-table"
              key={day}
              role="region"
              aria-label={`Hourly forecast: ${dayLabel(day)}`}
              tabIndex={0}
            >
              <table>
                <caption>Next viable: {dayLabel(day)}</caption>
                <thead>
                  <tr>
                    {["Time (UK)", "Temp", "Rain", "Wind", "Cloud"].map(
                      (name) => (
                        <th scope="col" key={name}>
                          {name}
                        </th>
                      ),
                    )}
                  </tr>
                </thead>
                <tbody>
                  {selected.hours
                    .filter(
                      (hour) =>
                        hour[0] >= cutoff(now) &&
                        isViable(hour) &&
                        ukDay(hour[0]) === day,
                    )
                    .sort((a, b) => a[0] - b[0])
                    .map((hour) => (
                      <tr key={hour[0]}>
                        <th scope="row">{ukTime.format(hour[0] * 1000)}</th>
                        <td>{Math.round(hour[1])}°C</td>
                        <td>{hour[2].toFixed(1)} mm</td>
                        <td>{Math.round(hour[3])} km/h</td>
                        <td>{Math.round(hour[4])}%</td>
                      </tr>
                    ))}
                </tbody>
              </table>
            </div>
          ))}
        </aside>
      )}
      {filtered.length > 0 && (
        <Collapsible
          trigger={`Walks with a weather window (${filtered.length})`}
        >
          <ul className="hikes-results">
            {filtered.map((walk) => {
              const note = forecastNote(walk.forecast_fetched_at);
              return (
                <li key={walk.id}>
                  <Button label={walk.name} onClick={() => select(walk.id)} />
                  <span>
                    {walk.distance_km} km · {walk.ascent_m} m ·{" "}
                    {hoursFormat.format(walk.duration_h)} h
                    {note && <> · {note}</>}
                  </span>
                </li>
              );
            })}
          </ul>
        </Collapsible>
      )}
      {snapshot && (
        <Collapsible
          className="hikes-freshness"
          defaultIsOpen={false}
          trigger="Data freshness"
        >
          <div>
            <p>
              Data as of {timestamp(snapshot.asOf)} ·{" "}
              {forecastStatus(snapshot.asOf, null, now)}
            </p>
            <p>
              Site snapshot: {timestamp(snapshot.generatedAt)} ·{" "}
              {snapshotStatus(snapshot.generatedAt, now)}
            </p>
            <p>Latest forecast fetch: {timestamp(snapshot.fetchedAt)}.</p>
          </div>
        </Collapsible>
      )}
    </section>
  );
}
