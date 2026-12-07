<script>
  // Runs the book loader, then renders the hub's book page with its result.
  // At the hub SvelteKit ran the loader on the server before the page.
  import { untrack } from "svelte";
  import Book from "../routes/public/app/grimoire/book/[book]/+page.svelte";
  import { load } from "../routes/public/app/grimoire/book/[book]/load.js";
  import { corpusFetch } from "$lib/public/grimoire/admission.js";
  import Problem from "./Problem.svelte";
  import { page } from "./page.svelte.js";

  let data = $state(null);
  let failure = $state(null);

  // A new book or a new `from` cursor loads a new first page. A fragment
  // change must not: it only moves within the pages already shown.
  const request = $derived(
    `${page.params.book}?${page.url.searchParams.get("from") ?? ""}`,
  );

  $effect(() => {
    void request;
    let current = true;
    data = null;
    failure = null;
    untrack(() =>
      load({ params: page.params, url: page.url, fetch: corpusFetch }),
    ).then(
      (loaded) => {
        if (current) data = loaded;
      },
      (thrown) => {
        if (current) failure = thrown;
      },
    );
    return () => {
      current = false;
    };
  });
</script>

{#if data}
  <Book {data} />
{:else if failure}
  <Problem status={failure.status} />
{:else}
  <p class="opening">Opening reader…</p>
{/if}

<style>
  .opening {
    font-family: var(--font-mono);
    padding: 32px;
    color: var(--ink-2);
  }
</style>
