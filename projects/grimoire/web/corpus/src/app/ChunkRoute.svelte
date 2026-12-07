<script>
  // The chunk permalink: looks the chunk up, then replaces the location with
  // the reader positioned at it. At the hub the route's server load did this.
  import { onMount } from "svelte";
  import Opening from "../routes/public/app/grimoire/book/[book]/c/[chunk]/+page.svelte";
  import { load } from "../routes/public/app/grimoire/book/[book]/c/[chunk]/load.js";
  import { corpusFetch } from "$lib/public/grimoire/admission.js";
  import { goto } from "./navigation.js";
  import Problem from "./Problem.svelte";
  import { page } from "./page.svelte.js";

  let failure = $state(null);

  onMount(() => {
    load({ params: page.params, fetch: corpusFetch }).catch((thrown) => {
      if (thrown?.location) goto(thrown.location, { replaceState: true });
      else failure = thrown ?? {};
    });
  });
</script>

{#if failure}
  <Problem status={failure.status} />
{:else}
  <Opening />
{/if}
