<script>
  // The client-side router. The hub ran these views under SvelteKit with
  // ssr = false; here one bundle serves every view path and this component
  // maps the location to a view.
  import Route from "./Route.svelte";
  import { goto, onNavigate } from "./navigation.js";
  import { setPage } from "./page.svelte.js";
  import { match, redirected } from "./routes.js";

  function sync() {
    // Redirect-only paths never render. Two hops cover every chain.
    for (let hop = 0; hop < 2; hop += 1) {
      const next = redirected(new URL(location.href));
      if (!next) break;
      history.replaceState({}, "", next);
    }
    setPage(location.href);
  }
  onNavigate(sync);
  sync();

  function click(event) {
    const anchor = event.target.closest?.("a[href]");
    if (
      !anchor ||
      event.defaultPrevented ||
      event.button ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey ||
      anchor.target ||
      anchor.hasAttribute("download")
    )
      return;
    const next = new URL(anchor.href, location.href);
    if (next.origin !== location.origin) return;
    // A fragment of the page already shown is the browser's own scroll.
    if (
      next.hash &&
      next.pathname === location.pathname &&
      next.search === location.search
    )
      return;
    // Any other path (an asset, an API route) is a real request.
    if (match(next.pathname).surface === "missing") return;
    event.preventDefault();
    goto(next);
  }
</script>

<svelte:window onclick={click} onpopstate={sync} onhashchange={sync} />
<Route />
