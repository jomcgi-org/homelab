import { Fragment, type ReactNode } from "react";
import posts from "virtual:blog/index";
// The layers of Astryx come first, so its reset loses to the house package.
import { Shell } from "./Shell";
import { Callout, Foot, Hero, Mark, Page } from "@homelab/design-system-react";
import { BlogEmbed } from "./blog-embed";
import { Sections } from "./blog-sections";
import {
  Tags,
  formatDate,
  nextPost,
  retiredProject,
  wayOn,
} from "./blog-shared";
import type { Post } from "./blog-types";
import "./blog.css";

const SOURCE = "https://github.com/jomcgi-org/homelab/blob/main/";

/** The title, with the marker under each of its parts that the post names. The
 * generator of the manifest makes sure that each one is in the title once. */
function Title({ title, mark = [] }: Pick<Post, "title" | "mark">) {
  const parts = mark
    .map((text) => ({ text, start: title.indexOf(text) }))
    .sort((a, b) => a.start - b.start);
  let end = 0;
  return (
    <>
      {parts.map(({ text, start }) => {
        const before = title.slice(end, start);
        end = start + text.length;
        return (
          <Fragment key={text}>
            {before}
            <Mark>{text}</Mark>
          </Fragment>
        );
      })}
      {title.slice(end)}
    </>
  );
}

export function BlogPost({
  post,
  note,
  tagsAtEnd = false,
  children,
}: {
  post: Post;
  note?: ReactNode;
  /** The tags stand in the foot, so the text starts higher on the page. */
  tagsAtEnd?: boolean;
  children?: ReactNode;
}) {
  const snapshot = post.tags.includes("snapshot");
  const retired = retiredProject(post.tags);
  const next = nextPost(posts, post);
  const way = wayOn(post.tags);
  const tags = post.tags.length
    ? [{ name: "Tags", value: <Tags tags={post.tags} /> }]
    : [];
  const date = <time dateTime={post.date}>{formatDate(post.date)}</time>;
  return (
    <Shell current="/blog">
      <article className="post-room" data-snapshot={snapshot || undefined}>
        <Page className="post-page" sheet="B" motion="plotted">
          <Hero
            className="post-hero"
            kicker={{
              name: (
                <a className="post-up" href="/blog">
                  Blog
                </a>
              ),
              note: snapshot ? <>As of {date}</> : date,
            }}
            title={<Title title={post.title} mark={post.mark} />}
            lede={post.summary}
            facts={tagsAtEnd ? [] : tags}
          />
          {note}
          {retired && (
            <div className="blog-note" role="note">
              <Callout
                tone="note"
                title={`${retired} was retired in November 2026. `}
              >
                This post stays as history, so some details no longer match what
                runs.
              </Callout>
            </div>
          )}
          <div className="blog">
            {post.slug === "125b-on-a-4090" && (
              <section aria-labelledby="inference-demo">
                <h2 id="inference-demo">Inference Demo</h2>
                <p>
                  No further weight quantisation: the NVFP4 release on one 24 GB
                  card
                </p>
                <table>
                  <caption>Recorded on the RTX 4090</caption>
                  <thead>
                    <tr>
                      <th scope="col">Request</th>
                      <th scope="col">Input tokens</th>
                      <th scope="col">First token</th>
                      <th scope="col">Decode</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr>
                      <th scope="row">Read an incident report</th>
                      <td>21,878</td>
                      <td>6.95 s</td>
                      <td>45.4 tok/s</td>
                    </tr>
                    <tr>
                      <th scope="row">Rewrite a source file</th>
                      <td>23,723</td>
                      <td>7.33 s</td>
                      <td>46.3 tok/s</td>
                    </tr>
                  </tbody>
                </table>
                <BlogEmbed kind="research" label="Long-context research" />
                <BlogEmbed kind="coding" label="Agentic coding" />
                <a href="#post-body">Read the post ↓</a>
              </section>
            )}
            {!!post.toc.length && <Sections toc={post.toc} />}
            {children ?? (
              <div
                id="post-body"
                className="blog-prose"
                dangerouslySetInnerHTML={{
                  __html:
                    post.slug === "125b-on-a-4090"
                      ? post.html.replace(
                          /<h2 id="inference-demo">.*?<\/h2>\n/,
                          "",
                        )
                      : post.html,
                }}
              />
            )}
            {post.slug === "ember-conformance" && (
              <BlogEmbed kind="conformance" label="Conformance replay" />
            )}
          </div>
          <Foot
            className="post-foot"
            facts={[
              { name: "Date", value: date },
              {
                name: "Source",
                value: (
                  <a href={SOURCE + post.path}>{post.path.split("/").at(-1)}</a>
                ),
              },
              ...(next
                ? [
                    {
                      name: "Next post",
                      value: <a href={`/blog/${next.slug}`}>{next.title}</a>,
                    },
                  ]
                : []),
              { name: "jomcgi.dev", value: <a href={way.href}>{way.name}</a> },
              ...(tagsAtEnd ? tags : []),
            ]}
          />
        </Page>
      </article>
    </Shell>
  );
}
