import { useEffect, useMemo, useRef, useState } from "react";
import type { GraphEdge, GraphNode } from "../api/schema";
import { degrees, layoutGraph } from "../lib/graph-layout";
import "./explore.css";

interface CorpusGraphProps {
  nodes: GraphNode[];
  edges: GraphEdge[];
  /** The node drawn at the centre and marked, such as an ego graph's focus. */
  focusId?: string | null;
  /** Called with a node's id when a pointer selects it. */
  onSelect?: (id: string) => void;
  /** What the graph shows, for screen readers: "Graph of the world". */
  label: string;
}

const DEFAULT_WIDTH = 760;

/** The width of `element`, kept current as it resizes. */
function useWidth(element: React.RefObject<HTMLDivElement | null>) {
  const [width, setWidth] = useState(DEFAULT_WIDTH);
  useEffect(() => {
    const node = element.current;
    if (!node || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(([entry]) => {
      const next = Math.round(entry?.contentRect.width ?? 0);
      if (next > 0) setWidth(next);
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [element]);
  return width;
}

/**
 * The corpus graph: entities as points, relationships as lines. It is drawn
 * at the size of its container, so labels stay readable on a phone. Only the
 * best-connected nodes carry a label; every node names itself on hover.
 * Pointer users select a node here; the screen also lists the same entities
 * as links, for keyboard and screen reader users.
 */
export function CorpusGraph({
  nodes,
  edges,
  focusId = null,
  onSelect,
  label,
}: CorpusGraphProps) {
  const box = useRef<HTMLDivElement>(null);
  const width = useWidth(box);
  const height = Math.round(Math.min(560, Math.max(320, width * 0.7)));
  const layoutEdges = useMemo(
    () => edges.map((edge) => ({ from: edge.from, to: edge.to })),
    [edges],
  );
  const positions = useMemo(
    () =>
      layoutGraph(nodes, layoutEdges, {
        width,
        height,
        margin: 48,
        pinned: focusId,
      }),
    [nodes, layoutEdges, width, height, focusId],
  );
  const degree = useMemo(() => degrees(layoutEdges), [layoutEdges]);
  const labelled = useMemo(() => {
    const room = Math.max(6, Math.floor(width / 45));
    const ranked = [...nodes].sort(
      (a, b) => (degree.get(b.id) ?? 0) - (degree.get(a.id) ?? 0),
    );
    const ids = new Set(ranked.slice(0, room).map((node) => node.id));
    if (focusId) ids.add(focusId);
    return ids;
  }, [nodes, degree, width, focusId]);

  return (
    <div ref={box} className="corpus-graph">
      <svg
        role="img"
        aria-label={label}
        viewBox={`0 0 ${width} ${height}`}
        width={width}
        height={height}
      >
        <g className="corpus-graph-edges">
          {edges.map((edge, index) => {
            const from = positions.get(edge.from);
            const to = positions.get(edge.to);
            if (!from || !to) return null;
            return (
              <line
                key={`${edge.from}-${edge.to}-${index}`}
                x1={from.x}
                y1={from.y}
                x2={to.x}
                y2={to.y}
              >
                <title>{edge.rel_type.replaceAll("_", " ")}</title>
              </line>
            );
          })}
        </g>
        {nodes.map((node) => {
          const at = positions.get(node.id);
          if (!at) return null;
          const focus = node.id === focusId;
          const radius = focus
            ? 9
            : 3.5 + Math.min(5, Math.sqrt(degree.get(node.id) ?? 0));
          return (
            <g
              key={node.id}
              className="corpus-graph-node"
              data-focus={focus || undefined}
              data-id={node.id}
              transform={`translate(${at.x} ${at.y})`}
              onClick={onSelect ? () => onSelect(node.id) : undefined}
            >
              <title>{node.name}</title>
              <circle r={radius + 8} className="corpus-graph-hit" />
              <circle r={radius} />
              {labelled.has(node.id) && (
                <text
                  y={-radius - 5}
                  textAnchor="middle"
                  className="corpus-graph-label"
                >
                  {node.name.length > 28
                    ? `${node.name.slice(0, 26)}…`
                    : node.name}
                </text>
              )}
            </g>
          );
        })}
      </svg>
    </div>
  );
}
