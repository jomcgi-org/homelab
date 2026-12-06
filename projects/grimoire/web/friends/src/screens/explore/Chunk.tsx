import { useParams } from "react-router";
import { Button } from "@astryxdesign/core/Button";
import { Heading } from "@astryxdesign/core/Heading";
import { HStack, StackItem, VStack } from "@astryxdesign/core/Layout";
import { List, ListItem } from "@astryxdesign/core/List";
import { Text } from "@astryxdesign/core/Text";
import { typeLabel, useCorpusBooks, useCorpusChunk } from "../../api/corpus";
import { Loaded } from "../../app/Loaded";
import { Page } from "../../app/Page";
import { paths } from "../../app/paths";
import { HandoutText } from "../../handouts/HandoutText";
import "../../explore/explore.css";

/** One page of a book, with the entities it names and the pages around it. */
export function Chunk() {
  const { chunkId = "" } = useParams();
  const chunk = useCorpusChunk(chunkId);
  const books = useCorpusBooks();
  const bookName =
    chunk.data &&
    (books.data?.find((book) => book.book_id === chunk.data.book_id)
      ?.display_name ??
      chunk.data.book_id);
  return (
    <Page
      title={chunk.data?.section_path || bookName || "Page"}
      eyebrow={bookName ?? undefined}
      back={
        chunk.data
          ? {
              href: paths.corpusBook(chunk.data.book_id),
              label: "Back to the book",
            }
          : { href: paths.corpusBooks, label: "Back to the books" }
      }
    >
      <Loaded query={chunk} what="this page">
        {(page) => {
          const nav = (
            <HStack gap={2} vAlign="center">
              <Button
                label="Previous page"
                href={
                  page.prev_id ? paths.corpusChunk(page.prev_id) : undefined
                }
                isDisabled={!page.prev_id}
              />
              <StackItem size="fill">
                <Text type="body" color="secondary" align="center">
                  {page.seq !== null && page.seq !== undefined
                    ? `Page ${page.seq + 1} of ${page.chunk_count}`
                    : ""}
                </Text>
              </StackItem>
              <Button
                label="Next page"
                href={
                  page.next_id ? paths.corpusChunk(page.next_id) : undefined
                }
                isDisabled={!page.next_id}
              />
            </HStack>
          );
          return (
            <VStack gap={5}>
              {page.image_url && (
                <img
                  className="corpus-image"
                  src={page.image_url}
                  alt={page.content || "A scan from the book"}
                  loading="lazy"
                />
              )}
              {!page.image_url && <HandoutText markdown={page.content} />}
              {nav}
              {page.entities.length > 0 && (
                <VStack gap={3}>
                  <Heading level={2}>On this page</Heading>
                  <List hasDividers density="compact">
                    {page.entities.map((entity) => (
                      <ListItem
                        key={entity.id}
                        label={entity.name}
                        description={typeLabel(entity.entity_type)}
                        href={paths.corpusEntity(entity.id)}
                      />
                    ))}
                  </List>
                </VStack>
              )}
            </VStack>
          );
        }}
      </Loaded>
    </Page>
  );
}
