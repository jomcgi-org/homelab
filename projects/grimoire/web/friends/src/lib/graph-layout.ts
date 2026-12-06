/**
 * A force-directed layout for the corpus graph, computed once and returned as
 * positions in a fixed box. The same nodes and edges always give the same
 * layout: each node starts at a point derived from its id, and nothing is
 * random. There is no animation, so reduced motion needs no special case.
 */

export interface LayoutNode {
  id: string;
}

export interface LayoutEdge {
  from: string;
  to: string;
}

export interface Point {
  x: number;
  y: number;
}

export interface LayoutOptions {
  width: number;
  height: number;
  /** Space kept free at each side of the box, for labels. */
  margin?: number;
  iterations?: number;
  /** A node kept at the centre, such as the focus of an ego graph. */
  pinned?: string | null;
}

function hash(id: string): number {
  let h = 2166136261;
  for (let i = 0; i < id.length; i++) {
    h ^= id.charCodeAt(i);
    h = Math.imul(h, 16777619) >>> 0;
  }
  return h;
}

/** The positions of `nodes`, keyed by id, inside `width` by `height`. */
export function layoutGraph(
  nodes: LayoutNode[],
  edges: LayoutEdge[],
  options: LayoutOptions,
): Map<string, Point> {
  const {
    width,
    height,
    margin = 40,
    iterations = 300,
    pinned = null,
  } = options;
  const result = new Map<string, Point>();
  if (nodes.length === 0) return result;
  // Sort, so the order the server sends does not change the layout.
  nodes = [...nodes].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const n = nodes.length;
  const index = new Map(nodes.map((node, i) => [node.id, i]));
  const xs = new Float64Array(n);
  const ys = new Float64Array(n);
  nodes.forEach((node, i) => {
    const h = hash(node.id);
    const angle = ((h % 3600) / 3600) * 2 * Math.PI;
    const radius = 0.2 + ((h >>> 12) % 1000) / 1250;
    xs[i] = Math.cos(angle) * radius;
    ys[i] = Math.sin(angle) * radius;
  });
  const pin = pinned === null ? undefined : index.get(pinned);
  if (pin !== undefined) {
    xs[pin] = 0;
    ys[pin] = 0;
  }
  const links = edges
    .map((edge) => [index.get(edge.from), index.get(edge.to)] as const)
    .filter(
      (pair): pair is readonly [number, number] =>
        pair[0] !== undefined && pair[1] !== undefined && pair[0] !== pair[1],
    );

  // Fruchterman-Reingold in a unit square, with a cooling step size.
  const k = Math.sqrt(1 / n);
  const dx = new Float64Array(n);
  const dy = new Float64Array(n);
  for (let step = 0; step < iterations; step++) {
    dx.fill(0);
    dy.fill(0);
    for (let i = 0; i < n; i++) {
      for (let j = i + 1; j < n; j++) {
        let ddx = xs[i]! - xs[j]!;
        let ddy = ys[i]! - ys[j]!;
        let d2 = ddx * ddx + ddy * ddy;
        if (d2 < 1e-9) {
          // Two nodes on one point: push them apart along a fixed axis.
          ddx = 1e-3 * (i - j);
          ddy = 1e-3;
          d2 = ddx * ddx + ddy * ddy;
        }
        const force = (k * k) / d2;
        dx[i]! += ddx * force;
        dy[i]! += ddy * force;
        dx[j]! -= ddx * force;
        dy[j]! -= ddy * force;
      }
    }
    for (const [a, b] of links) {
      const ddx = xs[a]! - xs[b]!;
      const ddy = ys[a]! - ys[b]!;
      const d = Math.sqrt(ddx * ddx + ddy * ddy) || 1e-6;
      const force = d / k;
      dx[a]! -= ddx * force;
      dy[a]! -= ddy * force;
      dx[b]! += ddx * force;
      dy[b]! += ddy * force;
    }
    const temperature = 0.1 * (1 - step / iterations) + 0.002;
    for (let i = 0; i < n; i++) {
      if (i === pin) continue;
      // A weak pull to the centre keeps unconnected parts on screen.
      dx[i]! -= xs[i]! * 0.5;
      dy[i]! -= ys[i]! * 0.5;
      const length = Math.sqrt(dx[i]! * dx[i]! + dy[i]! * dy[i]!) || 1e-9;
      const move = Math.min(length, temperature);
      xs[i]! += (dx[i]! / length) * move;
      ys[i]! += (dy[i]! / length) * move;
    }
  }

  // Fit the result into the box, keeping the aspect of the layout.
  let minX = Infinity;
  let maxX = -Infinity;
  let minY = Infinity;
  let maxY = -Infinity;
  for (let i = 0; i < n; i++) {
    minX = Math.min(minX, xs[i]!);
    maxX = Math.max(maxX, xs[i]!);
    minY = Math.min(minY, ys[i]!);
    maxY = Math.max(maxY, ys[i]!);
  }
  const spanX = maxX - minX || 1;
  const spanY = maxY - minY || 1;
  const scale = Math.min(
    (width - 2 * margin) / spanX,
    (height - 2 * margin) / spanY,
  );
  const offsetX = (width - spanX * scale) / 2;
  const offsetY = (height - spanY * scale) / 2;
  nodes.forEach((node, i) => {
    result.set(node.id, {
      x: n === 1 ? width / 2 : offsetX + (xs[i]! - minX) * scale,
      y: n === 1 ? height / 2 : offsetY + (ys[i]! - minY) * scale,
    });
  });
  return result;
}

/** Edge count per node id, for label priority and node size. */
export function degrees(edges: LayoutEdge[]): Map<string, number> {
  const count = new Map<string, number>();
  for (const edge of edges) {
    count.set(edge.from, (count.get(edge.from) ?? 0) + 1);
    count.set(edge.to, (count.get(edge.to) ?? 0) + 1);
  }
  return count;
}
