import { useDeferredValue, useState } from "react";
import { useSearchParams } from "react-router";
import { Button } from "@astryxdesign/core/Button";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { HStack, StackItem, VStack } from "@astryxdesign/core/Layout";
import { List, ListItem } from "@astryxdesign/core/List";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { Text } from "@astryxdesign/core/Text";
import { TextInput } from "@astryxdesign/core/TextInput";
import {
  isLens,
  LENSES,
  typeLabel,
  useCorpusAdventures,
  useCorpusBooks,
  useCorpusSearch,
  useEgoGraph,
  useScopeGraph,
  type Lens,
} from "../../api/corpus";
import type { CorpusGraph as Graph } from "../../api/schema";
import { Loaded } from "../../app/Loaded";
import { Page } from "../../app/Page";
import { paths } from "../../app/paths";
import { CorpusGraph } from "../../explore/CorpusGraph";
import "../../explore/explore.css";

const EVERYTHING = "everything";

/**
 * The corpus graph. Scope picks the slice of the books (everything, one
 * adventure or one book) and lens picks what to view in it. Selecting an
 * entity re-centres the graph on it and its neighbours. Scope, lens and focus
 * are in the address, so a view can be shared.
 */
export function Explore() {
  const [params, setParams] = useSearchParams();
  const scope = params.get("scope") || EVERYTHING;
  const lensParam = params.get("lens");
  const lens: Lens = isLens(lensParam) ? lensParam : "world";
  const focus = params.get("focus");
  const [q, setQ] = useState("");
  const query = useDeferredValue(q.trim());

  const update = (next: { scope?: string; lens?: string; focus?: string }) => {
    const merged = { scope, lens, focus: focus ?? undefined, ...next };
    const search = new URLSearchParams();
    if (merged.scope && merged.scope !== EVERYTHING)
      search.set("scope", merged.scope);
    if (merged.lens && merged.lens !== "world") search.set("lens", merged.lens);
    if (merged.focus) search.set("focus", merged.focus);
    setParams(search);
  };

  const scopeGraph = useScopeGraph(scope, lens, focus === null);
  const egoGraph = useEgoGraph(focus, scope, lens);
  const graph = focus === null ? scopeGraph : egoGraph;

  return (
    <Page
      title="Explore the books"
      back={{ href: paths.lobby, label: "Back to Grimoire" }}
      width={1100}
      actions={<Button label="Books" href={paths.corpusBooks} />}
    >
      <VStack gap={5}>
        <TextInput
          type="search"
          label="Search the books"
          value={q}
          onChange={setQ}
          hasClear
          placeholder="A name, a place or a phrase"
          width="100%"
        />
        {query ? (
          <SearchResults q={query} />
        ) : (
          <VStack gap={4}>
            <HStack gap={4} wrap="wrap" vAlign="end">
              <ScopePicker
                scope={scope}
                onChange={(value) => update({ scope: value, focus: "" })}
              />
              <div className="explore-lens-desktop">
                <SegmentedControl
                  label="Lens"
                  value={lens}
                  onChange={(value) => update({ lens: value })}
                >
                  {LENSES.map((item) => (
                    <SegmentedControlItem
                      key={item.value}
                      value={item.value}
                      label={item.label}
                    />
                  ))}
                </SegmentedControl>
              </div>
              <div className="explore-lens-mobile">
                <Selector
                  label="Lens"
                  options={LENSES.map((item) => ({
                    value: item.value,
                    label: item.label,
                  }))}
                  value={lens}
                  onChange={(value) => value && update({ lens: value })}
                  presentation="adaptive"
                  width="100%"
                />
              </div>
            </HStack>
            <Loaded query={graph} what="the graph">
              {(data) => (
                <GraphView
                  graph={data}
                  focus={focus}
                  onFocus={(id) => update({ focus: id })}
                  onClear={() => update({ focus: "" })}
                />
              )}
            </Loaded>
          </VStack>
        )}
      </VStack>
    </Page>
  );
}

function ScopePicker({
  scope,
  onChange,
}: {
  scope: string;
  onChange: (scope: string) => void;
}) {
  const adventures = useCorpusAdventures();
  const books = useCorpusBooks();
  const options = [
    { value: EVERYTHING, label: "All the books" },
    {
      type: "section" as const,
      title: "Adventures",
      options: (adventures.data ?? []).map((adventure) => ({
        value: `adventure:${adventure.id}`,
        label: adventure.name,
        description: adventure.book_display_name ?? undefined,
      })),
    },
    {
      type: "section" as const,
      title: "Books",
      options: (books.data ?? []).map((book) => ({
        value: `book:${book.book_id}`,
        label: book.display_name,
      })),
    },
  ];
  return (
    <Selector
      label="Scope"
      options={options}
      value={scope}
      onChange={(value) => onChange(value ?? EVERYTHING)}
      hasSearch
      searchPlaceholder="Find an adventure or a book"
      isLoading={adventures.isLoading || books.isLoading}
      presentation="adaptive"
      width={320}
    />
  );
}

function GraphView({
  graph,
  focus,
  onFocus,
  onClear,
}: {
  graph: Graph;
  focus: string | null;
  onFocus: (id: string) => void;
  onClear: () => void;
}) {
  if (graph.nodes.length === 0)
    return (
      <EmptyState
        isCompact
        title="Nothing to show"
        description="No entity of this scope fits this lens. Try another lens."
        actions={
          focus ? (
            <Button label="Show the scope" onClick={onClear} />
          ) : undefined
        }
      />
    );
  const focused = graph.nodes.find((node) => node.id === focus);
  const others = graph.nodes.filter((node) => node.id !== focus);
  return (
    <VStack gap={4}>
      {focused && (
        <HStack gap={3} wrap="wrap" vAlign="center">
          <StackItem size="fill">
            <Text type="body">
              {focused.name} · {typeLabel(focused.entity_type)} ·{" "}
              {others.length} connected
            </Text>
          </StackItem>
          <Button
            label="Open entry"
            variant="primary"
            href={paths.corpusEntity(focused.id)}
          />
          <Button label="Show the scope" onClick={onClear} />
        </HStack>
      )}
      <CorpusGraph
        nodes={graph.nodes}
        edges={graph.edges}
        focusId={focus}
        onSelect={onFocus}
        label={
          focused
            ? `Graph of ${focused.name} and ${others.length} connected entities`
            : `Graph of ${graph.nodes.length} entities`
        }
      />
      {!focused && graph.total > graph.nodes.length && (
        <Text type="body" color="secondary">
          Showing the {graph.nodes.length} best-connected of {graph.total}{" "}
          entities. Search or pick a smaller scope to see the others.
        </Text>
      )}
      <List hasDividers density="compact" header="Entities in the graph">
        {(focused ? others : graph.nodes).map((node) => (
          <ListItem
            key={node.id}
            label={node.name}
            description={typeLabel(node.entity_type)}
            href={paths.corpusEntity(node.id)}
          />
        ))}
      </List>
    </VStack>
  );
}

function SearchResults({ q }: { q: string }) {
  const search = useCorpusSearch(q);
  return (
    <Loaded query={search} what="the search results">
      {(results) =>
        results.entities.length === 0 && results.lore.length === 0 ? (
          <Text type="body" color="secondary">
            Nothing in the books matches “{q}”.
          </Text>
        ) : (
          <VStack gap={5}>
            {results.entities.length > 0 && (
              <List hasDividers header="Entities">
                {results.entities.map((entity) => (
                  <ListItem
                    key={entity.id}
                    label={entity.name}
                    description={typeLabel(entity.entity_type)}
                    href={paths.corpusEntity(entity.id)}
                  />
                ))}
              </List>
            )}
            {results.lore.length > 0 && (
              <List hasDividers header="In the text">
                {results.lore.map((hit) => (
                  <ListItem
                    key={hit.chunk_id}
                    label={hit.section_path ?? hit.display_name}
                    description={
                      hit.preview
                        ? `${hit.display_name} · ${hit.preview.slice(0, 140)}…`
                        : hit.display_name
                    }
                    href={paths.corpusChunk(hit.chunk_id)}
                  />
                ))}
              </List>
            )}
          </VStack>
        )
      }
    </Loaded>
  );
}
