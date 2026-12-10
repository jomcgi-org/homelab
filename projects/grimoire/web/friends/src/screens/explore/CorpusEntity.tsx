import { useNavigate, useParams } from "react-router";
import { Button } from "@astryxdesign/core/Button";
import { Heading } from "@astryxdesign/core/Heading";
import { VStack } from "@astryxdesign/core/Layout";
import { List, ListItem } from "@astryxdesign/core/List";
import { Text } from "@astryxdesign/core/Text";
import {
  chunkImageUrl,
  typeLabel,
  useCorpusBooks,
  useCorpusEntity,
  useEgoGraph,
  useEntityMentions,
  useEntityRelationships,
} from "../../api/corpus";
import type { CorpusEntity as Entity } from "../../api/schema";
import { Loaded } from "../../app/Loaded";
import { Page } from "../../app/Page";
import { paths } from "../../app/paths";
import { CorpusGraph } from "../../explore/CorpusGraph";
import { KnowledgeDetails } from "../../knowledge/KnowledgeDetails";

const back = { href: paths.explore(), label: "Back to the graph" };

/** One entity of the books: its details, neighbours and where it appears. */
export function CorpusEntity() {
  const { entityId = "" } = useParams();
  const entity = useCorpusEntity(entityId);
  return (
    <Page
      title={entity.data?.name ?? "Entity"}
      eyebrow={entity.data && typeLabel(entity.data.entity_type)}
      back={back}
      width={960}
      actions={
        <Button
          label="Show in the graph"
          href={paths.explore({ focus: entityId, lens: "everything" })}
        />
      }
    >
      <Loaded query={entity} what="this entity">
        {(loaded) => <EntityBody entity={loaded} />}
      </Loaded>
    </Page>
  );
}

function EntityBody({ entity }: { entity: Entity }) {
  return (
    <VStack gap={6}>
      {entity.image_chunk_id && (
        <img
          className="corpus-image"
          src={chunkImageUrl(entity.image_chunk_id)}
          alt={`An illustration of ${entity.name} from the book`}
          loading="lazy"
        />
      )}
      <KnowledgeDetails
        entity={{
          id: entity.id,
          name: entity.name,
          entity_type: entity.entity_type,
          ...entity.details,
        }}
      />
      <Neighbours entityId={entity.id} />
      <Mentions entityId={entity.id} />
    </VStack>
  );
}

function Neighbours({ entityId }: { entityId: string }) {
  const navigate = useNavigate();
  const relationships = useEntityRelationships(entityId);
  const ego = useEgoGraph(entityId, "everything", "everything");
  return (
    <VStack gap={3}>
      <Heading level={2}>Connections</Heading>
      <Loaded query={relationships} what="the connections">
        {(rows) =>
          rows.length === 0 ? (
            <Text type="body" color="secondary">
              The books link this entity to nothing else.
            </Text>
          ) : (
            <VStack gap={4}>
              {ego.data && ego.data.nodes.length > 1 && (
                <CorpusGraph
                  nodes={ego.data.nodes}
                  edges={ego.data.edges}
                  focusId={entityId}
                  onSelect={(id) => navigate(paths.corpusEntity(id))}
                  label={`Graph of this entity and ${ego.data.nodes.length - 1} connected entities`}
                />
              )}
              <List hasDividers density="compact">
                {rows.map((row, index) => {
                  const phrase = row.rel_type.replaceAll("_", " ");
                  const relation =
                    row.direction === "out" ? phrase : `${phrase} this`;
                  return (
                    <ListItem
                      key={`${row.entity.id}-${row.rel_type}-${row.direction}-${index}`}
                      label={row.entity.name}
                      description={`${relation} · ${typeLabel(row.entity.entity_type)}`}
                      href={paths.corpusEntity(row.entity.id)}
                    />
                  );
                })}
              </List>
            </VStack>
          )
        }
      </Loaded>
    </VStack>
  );
}

function Mentions({ entityId }: { entityId: string }) {
  const mentions = useEntityMentions(entityId);
  const books = useCorpusBooks();
  const name = (bookId: string) =>
    books.data?.find((book) => book.book_id === bookId)?.display_name ?? bookId;
  return (
    <VStack gap={3}>
      <Heading level={2}>In the books</Heading>
      <Loaded query={mentions} what="where this entity appears">
        {(rows) =>
          rows.length === 0 ? (
            <Text type="body" color="secondary">
              No page names this entity.
            </Text>
          ) : (
            <List hasDividers>
              {rows.map((row) => (
                <ListItem
                  key={row.chunk_id}
                  label={[name(row.book_id), row.section_path]
                    .filter(Boolean)
                    .join(" · ")}
                  description={row.mention_text ?? row.preview ?? undefined}
                  href={paths.corpusChunk(row.chunk_id)}
                />
              ))}
            </List>
          )
        }
      </Loaded>
    </VStack>
  );
}
