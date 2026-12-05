<script>
  // What SvelteKit's error page showed at the hub: a path with no view, or a
  // loader that failed.
  import { libraryHref } from "$lib/public/grimoire/api.js";

  let { status = 503 } = $props();
</script>

<section class="problem">
  <h1>{status === 404 ? "Not found" : "Grimoire unavailable"}</h1>
  <p>
    {status === 404
      ? "There is no page at this address."
      : "The page could not be loaded. Try again shortly."}
  </p>
  <p><a href={libraryHref()}>Back to the Library &rarr;</a></p>
</section>

<style>
  .problem {
    max-width: 640px;
    margin: 0 auto;
    padding: 72px 32px 96px;
  }

  h1 {
    font-size: clamp(30px, 5vw, 40px);
    margin: 6px 0 18px;
  }

  p {
    color: var(--ink-2);
    font-size: 15px;
    line-height: 1.65;
    margin: 0 0 14px;
  }

  a {
    color: var(--accent-ink);
  }
</style>
