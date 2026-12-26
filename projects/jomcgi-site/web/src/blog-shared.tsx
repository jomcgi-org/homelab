import type { PostSummary } from "./blog-types";

export function formatDate(date: string) {
  return new Intl.DateTimeFormat("en-CA", {
    day: "numeric",
    month: "long",
    year: "numeric",
    timeZone: "UTC",
  }).format(new Date(`${date}T00:00:00Z`));
}
export function Tags({ tags }: { tags: string[] }) {
  return (
    <ul className="blog-tags" aria-label="Tags">
      {tags.map((tag) => (
        <li key={tag}>
          <a href={`/blog?tag=${tag}`}>{tag}</a>
        </li>
      ))}
    </ul>
  );
}

/** The tags of the filter of the list, the most used first. A tag helps when it
 * has two posts or more and leaves some out. With fewer than three such tags
 * the list needs no filter, and there is none. */
export function filterTags(
  posts: readonly PostSummary[],
): (readonly [tag: string, count: number])[] {
  const counts = new Map<string, number>();
  for (const { tags } of posts)
    for (const tag of tags) counts.set(tag, (counts.get(tag) ?? 0) + 1);
  const tags = [...counts].sort(
    (a, b) => b[1] - a[1] || a[0].localeCompare(b[0]),
  );
  const helps = tags.filter(([, count]) => count >= 2 && count < posts.length);
  return helps.length >= 3 ? tags : [];
}

/** Tags of projects that no longer run. A post with one stays as history and
 * says so. site-inputs.mjs keeps the same tags off the home page. */
export const RETIRED_PROJECTS: Record<string, string> = {
  embervm: "EmberVM",
};
export function retiredProject(tags: string[]): string | undefined {
  const tag = tags.find((tag) => Object.hasOwn(RETIRED_PROJECTS, tag));
  return tag ? RETIRED_PROJECTS[tag] : undefined;
}
