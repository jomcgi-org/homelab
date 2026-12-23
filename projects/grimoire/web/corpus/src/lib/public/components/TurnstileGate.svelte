<script>
  /**
   * Minimal Cloudflare Turnstile admission gate (ADR 005, Phase 2).
   *
   * The deliberate Phase 2 scope: render the challenge with the public site key,
   * and on solve exchange the token for a server-side session via the SSR proxy.
   * It carries NO chat UI: the caller's page restyles and places this gate.
   * Keep this a thin shell around the caller's `admit` (the testable admission
   * seam).
   *
   * The site key is public by design; the Turnstile *secret* never leaves the
   * FastAPI backend. The challenge script + iframe load from
   * https://challenges.cloudflare.com. The app sets no Content-Security-Policy
   * (a CSP hardening layer is deferred to a later pass).
   *
   * `admit` is the token-exchange seam and is REQUIRED: it takes the solved
   * Turnstile token and resolves to `{ ok }`. Each surface passes its own
   * helper (the Grimoire's `createChatSession` opens a fresh session; the
   * shared-snapshot "fork this chat" flow passes a variant that forks the
   * snapshot instead). There is no default: the old one was the retired notes
   * chat's helper, whose /chat/session route no longer exists, so a gate that
   * forgot to pass `admit` silently never admitted anyone. Keeping it a prop
   * lets one gate serve every admission path without duplicating the widget
   * lifecycle.
   *
   * @type {{
   *   siteKey: string,
   *   admit: (token: string) => Promise<{ ok: boolean }>,
   *   onAdmitted?: () => void,
   * }}
   */
  import { onMount } from "svelte";

  let { siteKey, admit, onAdmitted } = $props();

  const SCRIPT_SRC = "https://challenges.cloudflare.com/turnstile/v0/api.js";

  // null = waiting for a solve; "verifying" = exchanging the token; "ready" =
  // admitted (session cookie set); "error" = the check did not load, or it or
  // the admission failed. A failed admission waits for "Try again": a widget
  // that solves itself would otherwise ask a failing service without end.
  let status = $state(null);
  let widgetEl;
  // The id Turnstile returns from render(). Tracked so we render exactly once
  // per mount and can remove() the widget on unmount, keeping Turnstile's global
  // widget registry clean. Without this, an unmount (NEW CHAT re-gating, or SPA
  // navigation back to this page) orphans the widget and the next render fails
  // with "Cannot find Widget", so the solve callback never fires and no session
  // is ever created.
  let widgetId = null;

  async function onSolve(token) {
    status = "verifying";
    try {
      const { ok } = await admit(token);
      if (ok) {
        status = "ready";
        onAdmitted?.();
      } else {
        status = "error";
      }
    } catch {
      status = "error";
    }
  }

  function renderWidget() {
    if (!window.turnstile || !widgetEl || !siteKey) return;
    // Render at most once per mount. A second render() on the same element is
    // what triggers the "widget already rendered" / orphan errors.
    if (widgetId !== null) return;
    widgetId = window.turnstile.render(widgetEl, {
      sitekey: siteKey,
      callback: onSolve,
      "error-callback": () => {
        status = "error";
      },
    });
  }

  function removeWidget() {
    if (widgetId !== null && window.turnstile) {
      try {
        window.turnstile.remove(widgetId);
      } catch {
        // Widget already gone; nothing to clean up.
      }
    }
    widgetId = null;
  }

  // The script element that this gate waits for.
  let script = null;

  function stopWaiting() {
    script?.removeEventListener("load", onScript);
    script?.removeEventListener("error", onScript);
    script = null;
  }

  // A blocker can answer with an empty script, so "load" alone proves nothing.
  function onScript() {
    // An element loads only once: without the challenge the next try needs a
    // new one.
    if (!window.turnstile) script.remove();
    stopWaiting();
    if (window.turnstile) renderWidget();
    else status = "error";
  }

  /** Render the widget. Load the challenge script first if the page has none. */
  function start() {
    if (window.turnstile) return renderWidget();
    const present = document.querySelector(`script[src="${SCRIPT_SRC}"]`);
    script = present ?? document.createElement("script");
    script.addEventListener("load", onScript);
    script.addEventListener("error", onScript);
    if (present) return;
    script.src = SCRIPT_SRC;
    script.async = true;
    document.head.appendChild(script);
  }

  function retry() {
    status = null;
    // A token is good for one exchange: reset() makes the widget solve again.
    if (widgetId !== null) window.turnstile.reset(widgetId);
    else start();
  }

  onMount(() => {
    if (!siteKey) return undefined;
    start();
    // Remove the widget on unmount so the registry stays clean.
    return () => {
      stopWaiting();
      removeWidget();
    };
  });
</script>

{#if !siteKey}
  <p class="turnstile-gate__note">The books are unavailable right now.</p>
{:else}
  <div class="turnstile-gate">
    <div bind:this={widgetEl} class="turnstile-gate__widget"></div>
    {#if status === "verifying"}
      <p class="turnstile-gate__note">Verifying…</p>
    {:else if status === "error"}
      <p class="turnstile-gate__note" role="alert">Verification failed.</p>
      <button type="button" class="turnstile-gate__retry" onclick={retry}>
        Try again
      </button>
    {/if}
  </div>
{/if}

<style>
  .turnstile-gate {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .turnstile-gate__note {
    font-family: var(--mono);
    font-size: 13px;
    color: var(--ink);
  }
  .turnstile-gate__retry {
    align-self: flex-start;
    min-height: 40px;
    padding: 8px 18px;
    font-size: 12px;
    font-weight: 600;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    background: var(--sheet);
    color: var(--ink);
    border: 1px solid var(--stroke);
    border-radius: 0;
    cursor: pointer;
  }
  .turnstile-gate__retry:hover {
    color: var(--accent-ink);
    border-color: var(--accent-ink);
  }
</style>
