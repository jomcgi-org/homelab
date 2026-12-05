<script>
  // Public Grimoire app shell: a slim app-own topbar (wordmark + Library /
  // World nav) and a Turnstile gate around every view: a page only mounts
  // after admission. On the factory host every /api/grimoire read needs the
  // admission cookie, the Library and the reader included, so no route
  // renders outside the gate (the hub left those two ungated). No site
  // Nav/Footer: this is a standalone shareable app, not a page of the
  // portfolio site. noindex keeps the whole tree out of search regardless of
  // admission state.
  //
  // World is the merged Entities+Explore surface (a later task); until that
  // route lands, the legacy /entities, /entity/*, and /explore pages keep
  // working directly and are treated as "world" for nav highlighting so the
  // active tab reads correctly no matter which URL a visitor lands on.
  import { page } from "$app/stores";
  import TurnstileGate from "$lib/public/components/TurnstileGate.svelte";
  // The Grimoire's own admission seam: it POSTs the solved token to
  // /api/grimoire/admission, which sets the admission cookie. `admitted` is
  // true while the browser believes it holds that cookie; a 401 from any
  // corpus read clears it and this gate renders again.
  import {
    admit,
    admitted,
    markAdmitted,
  } from "$lib/public/grimoire/admission.js";
  import PageTurn from "$lib/public/grimoire/PageTurn.svelte";
  import ConstellationDock from "$lib/public/grimoire/ConstellationDock.svelte";
  import GrimoireSheet from "$lib/public/grimoire/GrimoireSheet.svelte";

  let { data, children } = $props();

  // The homepage at the app root is a static pitch page: no corpus content,
  // no /api/grimoire fetches, so it renders OUTSIDE the Turnstile gate.
  const isHome = $derived(($page.route.id ?? "") === "/public/app/grimoire");

  // Highlight the active topbar link. World covers its own future route
  // (/world) plus the legacy /entities, /entity/*, and /explore paths it
  // will absorb: those still 404-redirect today (Task 5), but the nav
  // should already read as World when a visitor lands on one of them
  // directly (e.g. an old bookmarked link). Every other page (library,
  // book reader, adventures) is the library flow; the homepage highlights
  // nothing.
  const section = $derived.by(() => {
    const id = $page.route.id ?? "";
    if (
      id.includes("/world") ||
      id.includes("/entities") ||
      id.includes("/entity/") ||
      id.includes("/explore")
    )
      return "world";
    if (id.includes("/chat")) return "chat";
    if (isHome) return "home";
    return "library";
  });

  // Top-level section used to key the page-turn transition: the book/*
  // segment reads as its own section (distinct from the library index) even
  // though it's grouped with library for nav highlighting.
  const pageTurnSegment = $derived.by(() => {
    const id = $page.route.id ?? "";
    if (id.startsWith("/public/app/grimoire/book/")) return "book";
    return section;
  });

  // The chat page renders its own large "session constellation" panel
  // (routes/public/app/grimoire/chat/+page.svelte) fed by the same shared
  // store; showing the dock there too would double the same graph on
  // screen, so the dock skips the chat route specifically.
  const showDock = $derived(!($page.route.id ?? "").includes("/chat"));
</script>

<!-- The landing page (isHome) sets its own title, description, and robots
     meta in its +page.svelte: Svelte does not let a page override a layout's
     svelte:head tags, it only appends, so duplicating a conflicting title or
     robots tag here would leave two of each in the rendered head with no
     well-defined winner. Every other route in this tree stays link-shareable
     but not crawlable (kept out of search and off any sitemap/robots allow,
     regardless of admission), which is what this block covers. svelte:head
     itself cannot sit inside an {#if}, so the condition is on its children. -->
<svelte:head>
  {#if !isHome}
    <title>Grimoire · jomcgi.dev</title>
    <meta
      name="description"
      content="Browse the D&D sourcebooks loaded here, read them page by page, and look up the people, places and lore inside them."
    />
    <meta name="robots" content="noindex, nofollow" />
  {/if}
</svelte:head>

<GrimoireSheet {section} immersive={isHome}>
  {#if $admitted}
    <PageTurn section={pageTurnSegment}>
      {@render children()}
    </PageTurn>
  {:else}
    <section class="edition">
      <p class="ed-head">Grimoire Access</p>
      <div class="ed-body">
        <h1 class="grim-title">
          solve to <span class="gate-accent">explore.</span>
        </h1>
        <p>
          Bots? <em>Get outta here!</em>
        </p>
        <TurnstileGate
          siteKey={data.turnstileSiteKey}
          {admit}
          onAdmitted={markAdmitted}
        />
      </div>
    </section>
  {/if}

  {#if showDock}
    <ConstellationDock />
  {/if}
</GrimoireSheet>
