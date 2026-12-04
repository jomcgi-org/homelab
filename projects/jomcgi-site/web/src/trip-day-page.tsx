import { Button } from "@astryxdesign/core/Button";
import { Slider } from "@astryxdesign/core/Slider";
import { useEffect, useState } from "react";
import { readBoot, useTrip, photoUrl } from "./trips-data";
import { Elevation, LazyMap, PhotoGrid, TripFrame } from "./trips-ui";
import { dayLabel, groupByDay } from "./trips-model.mjs";
import type { Boot } from "./trips-types";
export function TripDayPage({ initial = readBoot() }: { initial?: Boot } = {}) {
  const state = useTrip(initial),
    trip = initial.trip,
    dayNumber = initial.dayNumber ?? 1;
  const [current, setCurrent] = useState(0);
  // Slider positions its thumb with dynamic styles. Mount it after hydration
  // so the static document satisfies the site style-src policy.
  const [hydrated, setHydrated] = useState(false);
  useEffect(() => setHydrated(true), []);
  const day = initial.days.find((d) => d.dayNumber === dayNumber);
  const photos = state.payload
    ? (groupByDay(state.payload.points, state.payload.trip.tz)
        .find((d) => d.dayNumber === dayNumber)
        ?.points.filter((p) => p.image) ?? [])
    : initial.photos;
  const photo = photos[current];
  async function step(index: number) {
    if (index < 0 || index >= initial.photoCount) return;
    if (index >= photos.length) {
      try {
        await state.load();
      } catch {
        return;
      }
    }
    setCurrent(index);
  }
  return (
    <TripFrame
      boot={initial}
      title={
        trip ? `${trip.short_title ?? trip.title} - Day ${dayNumber}` : "Day"
      }
      {...state}
    >
      {trip && day && (
        <>
          <h2>{dayLabel(trip.days, dayNumber)}</h2>
          <p>
            {day.date} · {day.distance} km · {initial.photoCount} photos
          </p>
          <nav className="trip-controls" aria-label="Days">
            {dayNumber > 1 && (
              <a
                href={`/trips/${encodeURIComponent(trip.slug)}/day/${dayNumber - 1}`}
              >
                ← Previous day
              </a>
            )}
            {dayNumber < initial.days.length && (
              <a
                href={`/trips/${encodeURIComponent(trip.slug)}/day/${dayNumber + 1}`}
              >
                Next day →
              </a>
            )}
          </nav>
          {state.photoBase && photo && (
            <section
              aria-label="Day photo viewer"
              onKeyDown={(event) => {
                if (event.defaultPrevented) return;
                if (event.key === "ArrowLeft") void step(current - 1);
                if (event.key === "ArrowRight") void step(current + 1);
              }}
            >
              <img
                className="trip-day-photo"
                src={photoUrl(state.photoBase, photo.image!, "display")}
                alt={`Photo ${current + 1} · ${photo.taken_at}`}
                width="1920"
                height="1080"
              />
              <div className="trip-controls">
                <Button
                  label="Previous photo"
                  isDisabled={current === 0}
                  onClick={() => void step(current - 1)}
                />
                {hydrated && (
                  <Slider
                    label="Photo position"
                    min={1}
                    max={Math.max(2, initial.photoCount)}
                    isDisabled={initial.photoCount === 1}
                    value={current + 1}
                    onChange={(position: number) => void step(position - 1)}
                  />
                )}
                <span>
                  {current + 1} / {initial.photoCount}
                </span>
                <Button
                  label="Next photo"
                  isDisabled={current >= initial.photoCount - 1}
                  onClick={() => void step(current + 1)}
                />
              </div>
              <p>
                {photo.taken_at} · {photo.lat.toFixed(5)},{" "}
                {photo.lng.toFixed(5)}
                {photo.elevation != null
                  ? ` · ${Math.round(photo.elevation)} m`
                  : ""}
                {photo.iso ? ` · ISO ${photo.iso}` : ""}
                {photo.aperture ? ` · f/${photo.aperture}` : ""}
                {photo.shutter_speed ? ` · ${photo.shutter_speed} s` : ""}
              </p>
            </section>
          )}
          <Elevation series={initial.series} />
          <LazyMap
            slug={trip.slug}
            load={async () => {
              const data = await state.load();
              return groupByDay(data.points, data.trip.tz).filter(
                (d) => d.dayNumber === dayNumber,
              );
            }}
          />
          <PhotoGrid photos={photos} base={state.photoBase} />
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
      {!day && <p>No points for this day yet.</p>}
    </TripFrame>
  );
}
