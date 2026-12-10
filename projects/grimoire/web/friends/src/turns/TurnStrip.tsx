import { Badge } from "@astryxdesign/core/Badge";
import { Button } from "@astryxdesign/core/Button";
import { HStack, StackItem, VStack } from "@astryxdesign/core/Layout";
import { Text } from "@astryxdesign/core/Text";
import type { TurnOrder } from "../api/session";
import "./turns.css";

export interface TurnStripProps {
  order: TurnOrder;
  dm: boolean;
  /** Quick DM turn controls directly on the strip during a live encounter. */
  onPrevious?: () => void;
  onNext?: () => void;
  busy?: boolean;
}

/** What players see in place of a hidden entry's name. */
const MASKED = "???";

/** The turn order at a glance: round, entries and whose turn it is. */
export function TurnStrip({
  order,
  dm,
  onPrevious,
  onNext,
  busy = false,
}: TurnStripProps) {
  const entries = order?.entries ?? [];
  if (entries.length === 0) return null;
  const activeIndex = order?.active_index ?? null;
  return (
    <VStack gap={2} as="section" aria-label="Turn order">
      <HStack gap={2} vAlign="center" wrap="wrap">
        <StackItem size="fill">
          <Text type="label" color="secondary">
            Round {order?.round ?? 1}
          </Text>
        </StackItem>
        {dm && (onPrevious || onNext) && (
          <HStack gap={2} role="group" aria-label="Quick turn controls">
            {onPrevious && (
              <Button
                label="Previous turn"
                size="sm"
                isDisabled={busy}
                onClick={onPrevious}
              />
            )}
            {onNext && (
              <Button
                label="Next turn"
                variant="primary"
                size="sm"
                isLoading={busy}
                isDisabled={busy}
                onClick={onNext}
              />
            )}
          </HStack>
        )}
      </HStack>
      <ol className="turn-order">
        {entries.map((entry, index) => {
          const active = index === activeIndex;
          // Players already receive the server's projection. A hidden entry is
          // masked again here so a secret name cannot reach a player's page
          // even if a caller passes the DM's view.
          const concealed = entry.hidden === true && !dm;
          return (
            <li key={index} aria-current={active ? "step" : undefined}>
              <Text type="body" weight={active ? "semibold" : undefined}>
                {concealed ? MASKED : entry.label}
              </Text>
              {entry.hidden === true && dm && <Badge label="hidden" />}
              {active && <Badge variant="info" label="Active turn" />}
            </li>
          );
        })}
      </ol>
    </VStack>
  );
}
