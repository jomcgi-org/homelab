import { type MouseEvent, useEffect, useState } from "react";
import posts from "virtual:blog/index";
// The layers of Astryx come first, so its reset loses to the house package.
import { Shell } from "./Shell";
import { Row, Rows } from "@homelab/design-system-react";
import { filterTags, formatDate } from "./blog-shared";
import type { PostSummary } from "./blog-types";
import "./blog.css";

function selectedTag() {
  const tag = new URLSearchParams(window.location.search).get("tag") ?? "";
  return /^[a-z0-9][a-z0-9-]{0,23}$/.test(tag) ? tag : "";
}
/** The list of the blog, newest first. */
export function BlogIndex({ posts }: { posts: readonly PostSummary[] }) {
  const [selected, setSelected] = useState("");
  useEffect(() => {
    const update = () => setSelected(selectedTag());
    update();
    window.addEventListener("popstate", update);
    return () => window.removeEventListener("popstate", update);
  }, []);
  /** Changes the address and the list with no load of the page. */
  const choose = (tag: string) => (event: MouseEvent<HTMLAnchorElement>) => {
    if (
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return;
    event.preventDefault();
    window.history.pushState(null, "", event.currentTarget.href);
    setSelected(tag);
  };
  const tags = filterTags(posts);
  const visible = selected
    ? posts.filter((post) => post.tags.includes(selected))
    : posts;
  return (
    <Shell current="/blog">
      <div className="blog-index" data-motion="quiet">
        <h1>Blog</h1>
        {tags.length > 0 && (
          <nav aria-label="Filter by tag">
            <ul className="blog-tags">
              {[["", posts.length] as const, ...tags].map(([tag, count]) => (
                <li key={tag}>
                  <a
                    href={tag ? `/blog?tag=${tag}` : "/blog"}
                    aria-current={selected === tag ? "page" : undefined}
                    onClick={choose(tag)}
                  >
                    {tag || "All"} ({count})
                  </a>
                </li>
              ))}
            </ul>
          </nav>
        )}
        {!posts.length && <p>Nothing published yet.</p>}
        {posts.length > 0 && selected && (
          <div className="blog-chosen">
            <p role="status">
              {visible.length
                ? `Posts with the tag ${selected}`
                : "No post has this tag"}
            </p>
            <a href="/blog" onClick={choose("")}>
              All posts
            </a>
          </div>
        )}
        {visible.length > 0 && (
          <Rows label="Blog posts">
            {visible.map((post) => (
              <Row
                key={post.slug}
                className="blog-row"
                href={`/blog/${post.slug}`}
                tag={<time dateTime={post.date}>{formatDate(post.date)}</time>}
                title={post.title}
                facts={post.summary}
              />
            ))}
          </Rows>
        )}
      </div>
    </Shell>
  );
}
export function BlogPage() {
  return <BlogIndex posts={posts} />;
}
