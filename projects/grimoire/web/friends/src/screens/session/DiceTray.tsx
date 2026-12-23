import { useState } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Card } from "@astryxdesign/core/Card";
import { useAnnounce } from "@astryxdesign/core/hooks";
import { HStack, VStack } from "@astryxdesign/core/Layout";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { Text } from "@astryxdesign/core/Text";
import { TextInput } from "@astryxdesign/core/TextInput";
import { afterCommand, rollDice } from "../../api/session";
import { useAction } from "../../app/useAction";
import { useRequestId } from "../../app/useRequestId";
import { sheetRolls } from "../../lib/sheet-rolls.js";
import type { Table } from "./useTable";

type Mode = "normal" | "adv" | "dis";
type Visibility = "table" | "dm" | "self";

interface RollOutcome {
  total: number;
  label: string;
  formula: string;
  rolls: number[];
  kept: number[];
}

/** A single bare d20 takes the tray's mode; any other formula is sent as typed. */
export function formulaWithMode(raw: string, mode: Mode): string {
  const trimmed = raw.trim();
  if (mode === "normal") return trimmed;
  const match = /^(d20|1d20)\s*([+-]\s*\d+)?$/i.exec(trimmed);
  if (!match) return trimmed;
  return `${match[1]}${mode}${match[2] ? match[2].replace(/\s+/g, "") : ""}`;
}

const SIDES = [4, 6, 8, 10, 12, 20, 100];

/** Server-rolled dice: quick dice, rolls from the approved sheet, or a formula. */
export function DiceTray({
  table,
  sessionId,
}: {
  table: Table;
  sessionId: string;
}) {
  const { viewer, characters } = table;
  const dm = viewer.dm;
  const campaignId = viewer.campaign.id;
  const sheet = dm ? null : (characters[0]?.approved ?? null);
  const [mode, setMode] = useState<Mode>("normal");
  const [kind, setKind] = useState("checks");
  const [formula, setFormula] = useState("1d20");
  const [label, setLabel] = useState("");
  const [visibility, setVisibility] = useState<Visibility>(dm ? "dm" : "table");
  const [lastRoll, setLastRoll] = useState<RollOutcome | null>(null);
  const announce = useAnnounce({ hasReplace: true });
  const request = useRequestId();
  const rollOnce = async (input: Parameters<typeof rollDice>[0]) => {
    const event = await rollDice({
      ...input,
      roll: { ...input.roll, request_id: request.idFor(input) },
    });
    request.settle(input);
    return event;
  };
  const roll = useAction(
    async (input: Parameters<typeof rollDice>[0]) => {
      const event = await rollOnce(input);
      // The answer to an earlier roll was lost, but its dice are in the story
      // by now, so this is a new roll.
      return table.events.some((shown) => shown.id === event.id)
        ? rollOnce(input)
        : event;
    },
    {
      invalidate: afterCommand(campaignId, sessionId),
      onSuccess: (event, input) => {
        const body = (event.body ?? {}) as Partial<RollOutcome>;
        if (typeof body.total === "number") {
          const outcome: RollOutcome = {
            total: body.total,
            label: body.label || input.roll.label || "Roll",
            formula: body.formula || input.roll.formula,
            rolls: Array.isArray(body.rolls) ? body.rolls : [],
            kept: Array.isArray(body.kept) ? body.kept : [],
          };
          setLastRoll(outcome);
          announce(`${outcome.label}: ${outcome.total} (${outcome.formula}).`);
        }
      },
    },
  );
  const send = (rollFormula: string, rollLabel = "") =>
    roll.run({
      campaignId,
      sessionId,
      roll: { formula: rollFormula, label: rollLabel, visibility },
    });
  const dex = sheet?.ability_modifiers?.dexterity;
  const initiative = formulaWithMode(
    `1d20${Number.isInteger(dex) && dex ? `${dex > 0 ? "+" : ""}${dex}` : ""}`,
    mode,
  );
  const initiativeMod = Number.isInteger(dex)
    ? dex! >= 0
      ? `+${dex}`
      : String(dex)
    : null;
  const presets = sheet
    ? (sheetRolls(sheet, kind, mode) as Array<{
        label: string;
        modifier: string;
        formula: string;
      }>)
    : [];
  return (
    <VStack gap={3}>
      {lastRoll && (
        <Card variant="muted">
          <HStack
            gap={3}
            vAlign="center"
            role="status"
            aria-label="Latest roll"
          >
            <Text type="large" weight="bold" hasTabularNumbers>
              {lastRoll.total}
            </Text>
            <VStack gap={0}>
              <Text type="body" weight="semibold">
                {lastRoll.label} · {lastRoll.formula}
              </Text>
              {lastRoll.rolls.length > 0 && (
                <Text type="body" size="sm" color="secondary">
                  Dice: {lastRoll.rolls.join(", ")}
                  {lastRoll.kept.length > 0
                    ? ` · Kept: ${lastRoll.kept.join(", ")}`
                    : ""}
                </Text>
              )}
            </VStack>
          </HStack>
        </Card>
      )}
      <HStack gap={3} wrap="wrap" vAlign="end">
        <SegmentedControl
          label="Roll mode"
          value={mode}
          onChange={(value) => setMode(value as Mode)}
        >
          <SegmentedControlItem value="normal" label="Normal" />
          <SegmentedControlItem value="adv" label="Advantage" />
          <SegmentedControlItem value="dis" label="Disadvantage" />
        </SegmentedControl>
        {sheet && (
          <Selector
            label="Sheet roll type"
            options={[
              { value: "checks", label: "Ability checks" },
              { value: "saves", label: "Saving throws" },
              { value: "attacks", label: "Attacks" },
            ]}
            value={kind}
            onChange={setKind}
            width={200}
          />
        )}
      </HStack>
      {presets.length > 0 && (
        <HStack gap={2} wrap="wrap" aria-label="Approved sheet rolls">
          {presets.map((preset) => (
            <Button
              key={preset.label}
              label={`${preset.label} (${preset.modifier})`}
              size="sm"
              isDisabled={roll.isPending}
              onClick={() => send(preset.formula, preset.label)}
            />
          ))}
        </HStack>
      )}
      <HStack gap={2} wrap="wrap" aria-label="Quick rolls">
        <Button
          label={
            initiativeMod !== null
              ? `Initiative (${initiativeMod})`
              : "Initiative"
          }
          size="sm"
          isDisabled={roll.isPending}
          onClick={() => send(initiative, "Initiative")}
        />
        {SIDES.map((sides) => (
          <Button
            key={sides}
            label={`d${sides}`}
            size="sm"
            isDisabled={roll.isPending}
            onClick={() =>
              send(
                sides === 20 && mode !== "normal" ? `d20${mode}` : `d${sides}`,
              )
            }
          />
        ))}
      </HStack>
      <HStack gap={2} wrap="wrap" vAlign="end">
        <TextInput
          label="Dice formula"
          placeholder="1d20+3, 1d8+1d6+4, 4d6dl1"
          value={formula}
          onChange={(value) => setFormula(value.slice(0, 64))}
          onEnter={() =>
            formula.trim() && send(formulaWithMode(formula, mode), label)
          }
          width={200}
        />
        <TextInput
          label="Roll label"
          placeholder="Search for traps"
          value={label}
          onChange={(value) => setLabel(value.slice(0, 200))}
          width={200}
        />
        <Selector
          label="Roll visibility"
          options={[
            { value: "table", label: "Everyone" },
            { value: "dm", label: dm ? "DM only" : "DM and me" },
            { value: "self", label: dm ? "Just me" : "My character and DM" },
          ]}
          value={visibility}
          onChange={(value) => setVisibility(value as Visibility)}
          width={200}
        />
        <Button
          label="Roll"
          variant="primary"
          isLoading={roll.isPending}
          isDisabled={!formula.trim()}
          onClick={() => send(formulaWithMode(formula, mode), label)}
        />
      </HStack>
    </VStack>
  );
}
