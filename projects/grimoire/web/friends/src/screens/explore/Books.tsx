import { Button } from "@astryxdesign/core/Button";
import { Heading } from "@astryxdesign/core/Heading";
import { HStack, VStack } from "@astryxdesign/core/Layout";
import { List, ListItem } from "@astryxdesign/core/List";
import { Text } from "@astryxdesign/core/Text";
import { useNavigate, useParams } from "react-router";
import {
  typeLabel,
  useCorpusAdventure,
  useCorpusBook,
  useCorpusBooks,
  useScopeGraph,
} from "../../api/corpus";
import type { CorpusAdventure } from "../../api/schema";
import { Loaded } from "../../app/Loaded";
import { Page } from "../../app/Page";
import { paths } from "../../app/paths";
import { CorpusGraph } from "../../explore/CorpusGraph";
import "../../explore/explore.css";

const count = (n: number, one: string, many: string) =>
  `${n} ${n === 1 ? one : many}`;

/** Every book of the corpus. */
export function Books() {
  const books = useCorpusBooks();
  return (
    <Page
      title="Books"
      back={{ href: paths.explore(), label: "Back to the graph" }}
    >
      <Loaded query={books} what="the books">
        {(rows) => (
          <List hasDividers>
            {rows.map((book) => (
              <ListItem
                key={book.book_id}
                label={book.display_name}
                description={`${count(book.entity_count, "entity", "entities")} · ${count(book.chunk_count, "page", "pages")}`}
                href={paths.corpusBook(book.book_id)}
              />
            ))}
          </List>
        )}
      </Loaded>
    </Page>
  );
}

function AdventureList({ adventures }: { adventures: CorpusAdventure[] }) {
  return (
    <List hasDividers>
      {adventures.map((adventure) => (
        <ListItem
          key={adventure.id}
          label={adventure.name}
          description={[
            adventure.level_range && `Levels ${adventure.level_range}`,
            count(adventure.entity_count ?? 0, "entity", "entities"),
          ]
            .filter(Boolean)
            .join(" · ")}
          href={paths.corpusAdventure(adventure.id)}
        />
      ))}
    </List>
  );
}

/** One book: its adventures and its chapters, each a way into the reader. */
export function Book() {
  const { bookId = "" } = useParams();
  const book = useCorpusBook(bookId);
  return (
    <Page
      title={book.data?.book.display_name ?? "Book"}
      eyebrow="Book"
      back={{ href: paths.corpusBooks, label: "Back to the books" }}
      actions={
        <Button
          label="Show in the graph"
          href={paths.explore({ scope: `book:${bookId}` })}
        />
      }
    >
      <Loaded query={book} what="this book">
        {(detail) => (
          <VStack gap={6}>
            {detail.adventures.length > 0 && (
              <VStack gap={3}>
                <Heading level={2}>Adventures</Heading>
                <AdventureList adventures={detail.adventures} />
              </VStack>
            )}
            <VStack gap={3}>
              <Heading level={2}>Contents</Heading>
              {detail.sections.length === 0 ? (
                <Text type="body" color="secondary">
                  This book has no pages yet.
                </Text>
              ) : (
                <VStack gap={1} as="ul" className="corpus-list">
                  {detail.sections
                    .filter((section) => section.depth < 3)
                    .map((section) => (
                      <li
                        key={section.section_path}
                        className="corpus-section"
                        data-depth={section.depth}
                      >
                        <Button
                          variant="ghost"
                          size="sm"
                          label={section.title}
                          href={paths.corpusChunk(section.first_chunk_id)}
                        />
                      </li>
                    ))}
                </VStack>
              )}
            </VStack>
          </VStack>
        )}
      </Loaded>
    </Page>
  );
}

const ORDER = ["npc", "location", "creature", "item", "faction"];

/** One adventure: what it is and every entity its pages name. */
export function Adventure() {
  const { adventureId = "" } = useParams();
  const navigate = useNavigate();
  const adventure = useCorpusAdventure(adventureId);
  const graph = useScopeGraph(`adventure:${adventureId}`, "everything");
  return (
    <Page
      title={adventure.data?.name ?? "Adventure"}
      eyebrow={adventure.data?.book_display_name ?? "Adventure"}
      back={
        adventure.data
          ? {
              href: paths.corpusBook(adventure.data.book_id),
              label: "Back to the book",
            }
          : { href: paths.corpusBooks, label: "Back to the books" }
      }
      width={960}
      actions={
        <Button
          label="Show in the graph"
          href={paths.explore({
            scope: `adventure:${adventureId}`,
            lens: "everything",
          })}
        />
      }
    >
      <Loaded query={adventure} what="this adventure">
        {(detail) => {
          const types = [
            ...new Set(detail.entities.map((entity) => entity.entity_type)),
          ].sort(
            (a, b) =>
              (ORDER.indexOf(a) + 1 || 99) - (ORDER.indexOf(b) + 1 || 99) ||
              a.localeCompare(b),
          );
          return (
            <VStack gap={6}>
              {(detail.summary || detail.level_range) && (
                <VStack gap={2}>
                  {detail.level_range && (
                    <Text type="label" color="secondary">
                      Levels {detail.level_range}
                    </Text>
                  )}
                  {detail.summary && <Text type="body">{detail.summary}</Text>}
                </VStack>
              )}
              {graph.data && graph.data.nodes.length > 1 && (
                <CorpusGraph
                  nodes={graph.data.nodes}
                  edges={graph.data.edges}
                  onSelect={(id) => navigate(paths.corpusEntity(id))}
                  label={`Graph of ${graph.data.nodes.length} entities of this adventure`}
                />
              )}
              {types.map((type) => {
                const entities = detail.entities.filter(
                  (entity) => entity.entity_type === type,
                );
                return (
                  <VStack gap={2} key={type}>
                    <HStack gap={2} vAlign="end">
                      <Heading level={2}>{typeLabel(type)}</Heading>
                      <Text type="body" color="secondary">
                        {entities.length}
                      </Text>
                    </HStack>
                    <List hasDividers density="compact">
                      {entities.map((entity) => (
                        <ListItem
                          key={entity.id}
                          label={entity.name}
                          href={paths.corpusEntity(entity.id)}
                        />
                      ))}
                    </List>
                  </VStack>
                );
              })}
            </VStack>
          );
        }}
      </Loaded>
    </Page>
  );
}
