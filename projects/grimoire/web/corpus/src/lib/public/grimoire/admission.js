// Client-side admission for the corpus views.
//
// The browser POSTs the solved Turnstile token to the corpus service's
// same-origin admission route. The service runs siteverify and sets the
// httpOnly admission cookie. This module is the single, testable seam for
// that call so the Svelte widget stays a thin shell around it.
import { writable } from "svelte/store";

const ADMISSION_PATH = "/api/grimoire/admission";

// The cookie is httpOnly, so the page cannot read it. This mark records that
// a challenge passed in this browser: with it the views mount without a new
// challenge, and a 401 from any corpus read clears it (see corpusFetch).
const MARK = "grimoire.admitted";

function remembered() {
  try {
    return localStorage.getItem(MARK) === "1";
  } catch {
    return false;
  }
}

function remember(value) {
  try {
    if (value) localStorage.setItem(MARK, "1");
    else localStorage.removeItem(MARK);
  } catch {
    // Storage blocked: admission then lasts for this page load only.
  }
}

/** True while this browser believes it holds the admission cookie. */
export const admitted = writable(remembered());

export function markAdmitted() {
  remember(true);
  admitted.set(true);
}

export function expireAdmission() {
  remember(false);
  admitted.set(false);
}

/**
 * Exchange a solved Turnstile token for the admission cookie.
 *
 * On success the service sets the httpOnly cookie; nothing of it reaches the
 * page, so this returns only an `ok` flag plus the HTTP status.
 *
 * @param {string} turnstileToken The token the Turnstile widget produced.
 * @param {typeof fetch} [fetchImpl] Injectable fetch (defaults to global fetch).
 * @returns {Promise<{ ok: boolean, status: number }>}
 */
export async function admit(turnstileToken, fetchImpl = fetch) {
  const resp = await fetchImpl(ADMISSION_PATH, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ token: turnstileToken }),
    // A stalled service must not leave the gate at "Verifying…".
    signal: AbortSignal.timeout(15_000),
  });
  return { ok: resp.ok, status: resp.status };
}

/**
 * fetch for every corpus read. A 401 means the admission cookie is missing
 * or expired, so the gate must render again.
 *
 * @param {RequestInfo | URL} input
 * @param {RequestInit} [init]
 */
export async function corpusFetch(input, init) {
  const res = await fetch(input, init);
  if (res.status === 401) expireAdmission();
  return res;
}
