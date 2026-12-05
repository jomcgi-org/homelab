// The two SvelteKit helpers the hub loaders use, for a bundle with no
// SvelteKit. A loader throws the returned object, as it did at the hub; the
// router follows a redirect and the route components render an error.
export function redirect(status, location) {
  return { status, location: String(location) };
}

export function error(status, message) {
  return { status, body: { message } };
}
