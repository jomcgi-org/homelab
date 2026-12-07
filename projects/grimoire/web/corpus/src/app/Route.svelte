<script>
  // The hub's root, public and Grimoire layouts around the view for the
  // current path. The layouts stay mounted across navigation, as they did
  // under SvelteKit; a page remounts when its path changes, not its query.
  import Root from "../routes/+layout.svelte";
  import Public from "../routes/public/+layout.svelte";
  import Layout from "../routes/public/app/grimoire/+layout.svelte";
  import Library from "../routes/public/app/grimoire/library/+page.svelte";
  import World from "../routes/public/app/grimoire/world/+page.svelte";
  import Entity from "../routes/public/app/grimoire/entity/[id]/+page.svelte";
  import Adventure from "../routes/public/app/grimoire/adventure/[id]/+page.svelte";
  import BookRoute from "./BookRoute.svelte";
  import ChunkRoute from "./ChunkRoute.svelte";
  import Problem from "./Problem.svelte";
  import { page } from "./page.svelte.js";

  // The corpus service writes the public Turnstile site key into the shell.
  const siteKey =
    document.querySelector('meta[name="turnstile-site-key"]')?.content ?? "";
</script>

<Root>
  <Public data={{}}>
    {#if page.surface === "missing"}
      <Problem status={404} />
    {:else}
      <Layout data={{ turnstileSiteKey: siteKey }}>
        {#key page.url.pathname}
          {#if page.surface === "library"}<Library />
          {:else if page.surface === "world"}<World />
          {:else if page.surface === "entity"}<Entity />
          {:else if page.surface === "adventure"}<Adventure />
          {:else if page.surface === "book"}<BookRoute />
          {:else if page.surface === "chunk"}<ChunkRoute />{/if}
        {/key}
      </Layout>
    {/if}
  </Public>
</Root>
