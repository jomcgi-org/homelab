/** A signal that aborts with `stop` or after `ms`. A read without a limit can
 * leave a page at its loading message for ever. Safari before 17.4 has no
 * AbortSignal.any for this. */
export function withLimit(ms: number, stop?: AbortSignal): AbortSignal {
  const limit = AbortSignal.timeout(ms);
  if (!stop) return limit;
  const either = new AbortController();
  for (const signal of [stop, limit]) {
    const end = () => either.abort(signal.reason);
    if (signal.aborted) end();
    signal.addEventListener("abort", end, { signal: either.signal });
  }
  return either.signal;
}

/** The largest data files have 300 KB on the wire. A phone with a weak signal
 * needs more than a minute for that. */
export const FILE_LIMIT_MS = 120_000;

/** Reads a data file that is named by its content. A deploy takes seconds to
 * reach every edge server. A server that is behind answers 404 for a new
 * file, and that answer has the file's one-year lifetime. So a 404 gets one
 * more read that skips the browser cache. */
export async function fetchDataFile(
  path: string,
  stop?: AbortSignal,
): Promise<Response> {
  const signal = withLimit(FILE_LIMIT_MS, stop);
  const response = await fetch(path, { signal });
  return response.status === 404
    ? fetch(path, { signal, cache: "reload" })
    : response;
}
