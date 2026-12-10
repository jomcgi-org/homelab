import {
  MetadataList,
  MetadataListItem,
} from "@astryxdesign/core/MetadataList";
import { Text } from "@astryxdesign/core/Text";
import { VStack } from "@astryxdesign/core/Layout";
import { HandoutText } from "../handouts/HandoutText";
import type { EntityProjection } from "../api/knowledge";
import { knowledgeFields } from "../lib/knowledge-fields.js";

const ACRONYMS = new Set(["npc", "hp", "ac", "cr", "dc", "xp", "dm", "pc"]);

/** Human-readable label for a snake_case entity field or type key. */
export const fieldLabel = (key: string) => {
  const words = key.replaceAll("_", " ").trim();
  if (!words) return "";
  if (ACRONYMS.has(words.toLowerCase())) return words.toUpperCase();
  return words[0]!.toUpperCase() + words.slice(1);
};

const MAX_DEPTH = 4;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Named stat-block entry such as a creature action or trait: `{ name, description/desc/text }`. */
function namedEntry(record: Record<string, unknown>) {
  if (typeof record.name !== "string" || !record.name.trim()) return null;
  const bodyKey = (["description", "desc", "text"] as const).find(
    (key) => typeof record[key] === "string" && record[key].trim() !== "",
  );
  if (!bodyKey) return null;
  const rest = Object.entries(record).filter(
    ([key, val]) =>
      key !== "name" &&
      key !== bodyKey &&
      val !== null &&
      val !== undefined &&
      val !== "",
  );
  return {
    name: record.name.trim(),
    body: record[bodyKey] as string,
    rest,
  };
}

function FieldValue({ value, depth = 0 }: { value: unknown; depth?: number }) {
  if (value === null || value === undefined) return null;
  if (typeof value === "string") return <HandoutText markdown={value} />;
  if (typeof value === "number" || typeof value === "boolean")
    return <Text type="body">{String(value)}</Text>;
  if (depth >= MAX_DEPTH) return <Text type="body">{String(value)}</Text>;
  if (Array.isArray(value)) {
    const items = value.filter((item) => item !== null && item !== undefined);
    if (items.length === 0) return null;
    return (
      <VStack gap={2} as="ul">
        {items.map((item, index) => {
          const entry = isRecord(item) ? namedEntry(item) : null;
          return (
            <li key={index}>
              {entry ? (
                <VStack gap={1}>
                  <Text type="body" weight="semibold">
                    {entry.name}
                  </Text>
                  <HandoutText markdown={entry.body} />
                  {entry.rest.length > 0 && (
                    <MetadataList>
                      {entry.rest.map(([label, extra]) => (
                        <MetadataListItem key={label} label={fieldLabel(label)}>
                          <FieldValue value={extra} depth={depth + 1} />
                        </MetadataListItem>
                      ))}
                    </MetadataList>
                  )}
                </VStack>
              ) : (
                <FieldValue value={item} depth={depth + 1} />
              )}
            </li>
          );
        })}
      </VStack>
    );
  }
  if (isRecord(value)) {
    const entry = namedEntry(value);
    if (entry) {
      return (
        <VStack gap={1}>
          <Text type="body" weight="semibold">
            {entry.name}
          </Text>
          <HandoutText markdown={entry.body} />
          {entry.rest.length > 0 && (
            <MetadataList>
              {entry.rest.map(([label, extra]) => (
                <MetadataListItem key={label} label={fieldLabel(label)}>
                  <FieldValue value={extra} depth={depth + 1} />
                </MetadataListItem>
              ))}
            </MetadataList>
          )}
        </VStack>
      );
    }
    const entries = Object.entries(value).filter(
      ([, item]) => item !== null && item !== undefined && item !== "",
    );
    if (entries.length === 0) return null;
    return (
      <MetadataList>
        {entries.map(([label, item]) => (
          <MetadataListItem key={label} label={fieldLabel(label)}>
            <FieldValue value={item} depth={depth + 1} />
          </MetadataListItem>
        ))}
      </MetadataList>
    );
  }
  return <Text type="body">{String(value)}</Text>;
}

/**
 * The knowledge fields of one projection. It lists exactly what the
 * projection carries: a partial projection shows only its revealed details,
 * and identity and bookkeeping columns are never shown as knowledge.
 */
export function KnowledgeDetails({ entity }: { entity: EntityProjection }) {
  const fields = knowledgeFields(entity) as Array<[string, unknown]>;
  return (
    <VStack gap={3}>
      {entity.recognition_only && (
        <Text type="body">You recognize this name.</Text>
      )}
      {fields.length > 0 && (
        <MetadataList label={{ position: "top" }}>
          {fields.map(([key, value]) => (
            <MetadataListItem key={key} label={fieldLabel(key)}>
              <FieldValue value={value} />
            </MetadataListItem>
          ))}
        </MetadataList>
      )}
    </VStack>
  );
}
