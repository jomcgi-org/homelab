import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { ToggleButton } from "@astryxdesign/core/ToggleButton";
import { useEffect, useState } from "react";
import { readBoot, useTrip } from "./trips-data";
import { DayList, LazyMap, PhotoGrid, TripFrame } from "./trips-ui";
import { groupByDay } from "./trips-model.mjs";
import type { Boot } from "./trips-types";
export function TripTimelinePage({
  initial = readBoot(),
}: { initial?: Boot } = {}) {
  const state = useTrip(initial),
    trip = initial.trip;
  const [view, setView] = useState("photos");
  const [selected, setSelected] = useState<string[]>([]);
  const photos = state.payload?.points.filter((p) => p.image) ?? initial.photos;
  const tags = [
    ...new Set(photos.flatMap((p) => p.tags).map((tag) => tag.toLowerCase())),
  ].sort();
  const filtered = selected.length
    ? photos.filter((p) =>
        p.tags.some((tag) => selected.includes(tag.toLowerCase())),
      )
    : photos;
  useEffect(() => {
    if (new URL(window.location.href).searchParams.get("view") === "map")
      setView("map");
  }, []);
  function changeView(value: string) {
    setView(value);
    const url = new URL(window.location.href);
    if (value === "map") url.searchParams.set("view", value);
    else url.searchParams.delete("view");
    window.history.replaceState(null, "", url);
  }
  return (
    <TripFrame
      boot={initial}
      title={trip ? `${trip.short_title ?? trip.title} - Timeline` : "Timeline"}
      {...state}
    >
      {trip && (
        <>
          <DayList boot={initial} />
          <div className="trip-controls">
            <ToggleButton
              label="Photos"
              isPressed={view === "photos"}
              onPressedChange={() => changeView("photos")}
            />
            <ToggleButton
              label="Map"
              isPressed={view === "map"}
              onPressedChange={() => changeView("map")}
            />
            <p>
              {filtered.length} / {initial.photoCount} photos
            </p>
          </div>
          {view === "map" ? (
            <LazyMap
              slug={trip.slug}
              load={async () => {
                const data = await state.load();
                return groupByDay(data.points, data.trip.tz);
              }}
            />
          ) : (
            <>
              {tags.length > 0 && (
                <fieldset>
                  <legend>Filter photos by tag</legend>
                  {tags.map((tag) => (
                    <CheckboxInput
                      key={tag}
                      label={tag}
                      value={selected.includes(tag)}
                      onChange={(checked) =>
                        setSelected((tags) =>
                          checked
                            ? [...tags, tag]
                            : tags.filter((t) => t !== tag),
                        )
                      }
                    />
                  ))}
                </fieldset>
              )}
              <PhotoGrid
                key={selected.join(",")}
                photos={filtered}
                base={state.photoBase}
              />
              {state.photoBase &&
                !state.payload &&
                initial.photoCount > photos.length && (
                  <Button
                    label={`Load all ${initial.photoCount} photos`}
                    onClick={() => void state.load().catch(() => {})}
                  />
                )}
            </>
          )}
        </>
      )}
    </TripFrame>
  );
}
