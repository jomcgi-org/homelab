import { describe, expect, it } from "vitest";
import { degrees, layoutGraph } from "./graph-layout";

const box = { width: 600, height: 400, margin: 40 };
const nodes = ["a", "b", "c", "d", "e"].map((id) => ({ id }));
const edges = [
  { from: "a", to: "b" },
  { from: "a", to: "c" },
  { from: "a", to: "d" },
  { from: "d", to: "e" },
  { from: "a", to: "missing" },
];

describe("layoutGraph", () => {
  it("places every node inside the box, away from the margin", () => {
    const positions = layoutGraph(nodes, edges, box);
    expect([...positions.keys()].sort()).toEqual(["a", "b", "c", "d", "e"]);
    for (const { x, y } of positions.values()) {
      expect(x).toBeGreaterThanOrEqual(39.9);
      expect(x).toBeLessThanOrEqual(560.1);
      expect(y).toBeGreaterThanOrEqual(39.9);
      expect(y).toBeLessThanOrEqual(360.1);
    }
  });

  it("gives the same layout for the same graph", () => {
    const first = layoutGraph(nodes, edges, box);
    const second = layoutGraph([...nodes].reverse(), edges, box);
    for (const node of nodes)
      expect(second.get(node.id)!.x).toBeCloseTo(first.get(node.id)!.x, 0);
  });

  it("keeps linked nodes nearer than unlinked ones", () => {
    const positions = layoutGraph(nodes, edges, box);
    const distance = (a: string, b: string) =>
      Math.hypot(
        positions.get(a)!.x - positions.get(b)!.x,
        positions.get(a)!.y - positions.get(b)!.y,
      );
    expect(distance("d", "e")).toBeLessThan(distance("b", "e"));
  });

  it("centres a single node and separates nodes with no edges", () => {
    expect(layoutGraph([{ id: "x" }], [], box).get("x")).toEqual({
      x: 300,
      y: 200,
    });
    const apart = layoutGraph([{ id: "x" }, { id: "y" }], [], box);
    expect(apart.get("x")).not.toEqual(apart.get("y"));
    expect(layoutGraph([], [], box).size).toBe(0);
  });
});

describe("degrees", () => {
  it("counts both ends of each edge", () => {
    const count = degrees(edges);
    expect(count.get("a")).toBe(4);
    expect(count.get("e")).toBe(1);
  });
});
