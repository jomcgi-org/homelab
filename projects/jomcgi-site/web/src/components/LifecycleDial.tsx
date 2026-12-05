import { useEffect, useRef, type ReactNode } from "react";
import {
  createLifecycleDial,
  type DialControls,
  type DialLayout,
  type DialModel,
  type DialState,
  type DialTone,
} from "./lifecycle-dial-engine";
import "./lifecycle-dial.css";

export type { DialControls, DialLayout, DialModel, DialState };

// Each tone is a probe element. Its colour comes from the stylesheet, so the
// canvas follows the page scheme and no colour is written in this file.
const TONES: readonly DialTone[] = [
  "bg",
  "panel",
  "ink",
  "ink2",
  "ctx",
  "line",
  "faint",
  "con",
  "rev",
  "sub",
  "focal",
];

/** A ring of stations with a wheel for the selected one, on a canvas. The
 * ring is the keyboard target for picking; the slider scrubs a run. `foot`
 * sits under the wheel of a selected station. */
export function LifecycleDial({
  models,
  layout,
  label,
  foot,
  onChange,
  controls,
}: {
  models: readonly DialModel[];
  layout: DialLayout;
  label: string;
  foot?: ReactNode;
  onChange?: (state: DialState) => void;
  /** Set to the dial's controls while it is on the page. */
  controls?: { current: DialControls | null };
}) {
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const slider = useRef<HTMLDivElement>(null);
  const dial = useRef<DialControls | null>(null);
  const changed = useRef(onChange);
  changed.current = onChange;
  useEffect(() => {
    const host = box.current!;
    const css = getComputedStyle(host);
    const font = (name: string, fallback: string) =>
      css.getPropertyValue(name).trim() || fallback;
    const probes = new Map(
      [...host.querySelectorAll<HTMLElement>("[data-tone]")].map((probe) => [
        probe.dataset.tone,
        probe,
      ]),
    );
    const made = createLifecycleDial({
      canvas: canvas.current!,
      slider: slider.current!,
      models,
      layout,
      fonts: {
        body: font("--font-family-body", "sans-serif"),
        code: font("--font-family-code", "monospace"),
      },
      tone: (name) => {
        const probe = probes.get(name);
        return (probe && getComputedStyle(probe).color) || "currentColor";
      },
      reduceMotion: window.matchMedia("(prefers-reduced-motion: reduce)")
        .matches,
      onChange: (state) => changed.current?.(state),
    });
    dial.current = made;
    if (controls) controls.current = made;
    changed.current?.(made.state());
    const scheme = window.matchMedia("(prefers-color-scheme: dark)");
    const retone = () => made.retone();
    scheme.addEventListener("change", retone);
    return () => {
      scheme.removeEventListener("change", retone);
      made.destroy();
      dial.current = null;
      if (controls) controls.current = null;
    };
  }, [models, layout, controls]);
  return (
    <div className="lifecycle-dial" ref={box} data-view="life">
      <canvas
        ref={canvas}
        tabIndex={0}
        role="application"
        aria-label={`${label}. Arrow keys move the selection round the ring, then through the inner nodes. Enter plays. Escape returns to the overview.`}
      />
      <div
        ref={slider}
        className="lifecycle-dial-scrub"
        data-view="life"
        tabIndex={0}
        role="slider"
        aria-orientation="horizontal"
        aria-label="Whole lifecycle"
        aria-valuemin={0}
        aria-valuemax={layout.stations.length}
        aria-valuenow={0}
        aria-valuetext="start of the lifecycle"
      />
      {foot && <div className="lifecycle-dial-foot">{foot}</div>}
      <span className="lifecycle-dial-tones" aria-hidden="true">
        {TONES.map((tone) => (
          <span key={tone} data-tone={tone} />
        ))}
      </span>
    </div>
  );
}
