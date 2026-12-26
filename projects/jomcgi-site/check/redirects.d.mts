export interface RedirectRule {
  from: string;
  to: string;
  status: number;
}
/** The rules of the `_redirects` file in a folder, in their order. */
export function redirectRules(dist: string): RedirectRule[];
/** The rule that the asset server applies to a path. */
export function matchRedirect(
  rules: RedirectRule[],
  path: string,
): RedirectRule | undefined;
