import { Fragment, useEffect, useState } from "react";
// The frame comes first: it names the layers of Astryx, so the reset of Astryx
// cannot win over the package.
import { Shell } from "./Shell";
import {
  Callout,
  Count,
  Figure,
  Flow,
  Hero,
  Key,
  Mark,
  Page,
  Row,
  Rows,
  Section,
  Stats,
  Table,
} from "@homelab/design-system-react";
import {
  REPO,
  REVIEWED,
  STALE_AFTER_DAYS,
  STATUS_LABEL,
  allProjects,
  claim,
  cloudHub,
  containmentIntro,
  homeCluster,
  lede,
  limits,
  method,
  nodes,
  paths,
  positions,
  principles,
  repoDir,
  repoFile,
  reviewAge,
  wholePrinciples,
  type PrincipleId,
  type Project,
  type Source,
  type Status,
} from "./homelab-data";
import { Stage } from "./homelab-stage";
import "./homelab.css";

const reviewedOn = new Date(`${REVIEWED}T12:00:00Z`).toLocaleDateString(
  "en-GB",
  { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" },
);

/** A count in the form of the Factory pages. Their helper comes with the reader
 * of the Factory data, which this page does not need. */
const number = (value: number) => value.toLocaleString("en-GB");
const count = (value: number, noun: string) =>
  `${number(value)} ${noun}${value === 1 ? "" : "s"}`;

/** How many days old the review is, known only in the browser. The page is
 * built once and viewed later, so the age is read at view time; the built
 * HTML never claims a freshness it cannot know. */
function useReviewAge() {
  const [age, setAge] = useState<number | null>(null);
  useEffect(() => setAge(reviewAge(REVIEWED, Date.now())), []);
  return age;
}

/** The stages in the order of their groups. The retired projects have a fold. */
const LISTED: Status[] = ["live", "moving", "not-deployed", "experiment"];

const principle = (id: PrincipleId) =>
  principles.find((each) => each.id === id)!;

/** The places in the repository that state a path. */
const Sources = ({ of }: { of: Source }) => (
  <>
    Source:{" "}
    {of.map((path, i) => (
      <Fragment key={path}>
        {i > 0 && ", "}
        <a href={path.endsWith(".md") ? repoFile(path) : repoDir(path)}>
          {path}
        </a>
      </Fragment>
    ))}
  </>
);

const ProjectRow = ({ project }: { project: Project }) => (
  <Row
    href={repoDir(project.path, project.ref)}
    title={project.name}
    facts={project.what}
  />
);

export function HomelabPage({
  projects = allProjects,
}: {
  projects?: readonly Project[];
} = {}) {
  const age = useReviewAge();
  const inStage = (status: Status) =>
    projects.filter((project) => project.status === status);
  const live = inStage("live").length;
  const retired = inStage("retired");
  const groups = LISTED.map((status) => ({
    status,
    projects: inStage(status),
  })).filter(({ projects }) => projects.length > 0);
  return (
    <Shell current="/homelab">
      <article className="homelab-room">
        <Page className="homelab" sheet="H" motion="plotted">
          <Hero
            kicker={{ name: "Homelab", note: "Overview" }}
            title={
              <>
                <Mark>
                  <Count>{number(nodes.servers + nodes.agents)}</Count> nodes
                </Mark>{" "}
                {claim}
              </>
            }
            lede={lede}
            facts={[
              {
                name: "Reviewed",
                value: <time dateTime={REVIEWED}>{reviewedOn}</time>,
              },
            ]}
            actions={[
              { name: "Factory", href: "/factory" },
              { name: "Blog", href: "/blog" },
              { name: "Repository", href: REPO },
            ]}
          />
          {age !== null && age > STALE_AFTER_DAYS && (
            <div className="homelab-stale">
              <Callout
                tone="note"
                title={`This page was last reviewed ${number(age)} days ago.`}
              >
                Treat what it says as history until it is checked again.
              </Callout>
            </div>
          )}
          <div className="homelab-numbers">
            <Stats
              numbers={[
                {
                  name: "Nodes",
                  value: number(nodes.servers + nodes.agents),
                  delta: `${count(nodes.servers, "k3s server")} and ${count(nodes.agents, "k3s agent")}`,
                },
                {
                  name: "Live projects",
                  value: number(live),
                  delta: `of ${number(projects.length)} listed`,
                },
              ]}
            />
          </div>

          <Section id="fit" title="How it fits">
            <p>{homeCluster.body}</p>
            {paths.map((path) => (
              <Fragment key={path.id}>
                <h3 className="homelab-path">{path.title}</h3>
                <Figure
                  claim={path.summary}
                  source={<Sources of={path.source} />}
                >
                  <Flow parts={path.flow} aria-label={path.title} />
                  <Key
                    rows={path.principles.map(principle).map((each, i) => ({
                      no: i + 1,
                      part: (
                        <>
                          <b className="homelab-principle">{each.title}</b>{" "}
                          {each.body}
                        </>
                      ),
                    }))}
                  />
                </Figure>
              </Fragment>
            ))}
          </Section>

          <Section id="containment" title="Containing a threat">
            <p>{containmentIntro}</p>
            <Table
              stack
              label="How far each position can reach"
              caption={
                <>
                  <b>How far each position can reach</b>{" "}
                  <span className="homelab-by-design">
                    By design. These are claims about the design, not test
                    results.
                  </span>
                </>
              }
              columns={[
                { head: "Position" },
                {
                  head: "Reach by design",
                  label: "Reach by design",
                  kind: "prose",
                },
              ]}
              rows={positions.map(({ who, reach }) => ({
                cells: [who, reach],
              }))}
            />
            {wholePrinciples.map(principle).map(({ id, title, body }) => (
              <Fragment key={id}>
                <h3>{title}</h3>
                <p>{body}</p>
              </Fragment>
            ))}
            <Callout tone="note" title="What this does not cover">
              {limits.map(({ text }) => text).join(" ")}
            </Callout>
          </Section>

          <Section id="method" title="Method">
            <p>{method.body}</p>
            <p className="homelab-method">
              {method.links.map((link) => (
                <a key={link.href} href={link.href}>
                  {link.label}
                </a>
              ))}
            </p>
          </Section>

          <Section
            id="projects"
            title={`${count(live, "live project")}, ${number(retired.length)} retired`}
          >
            <p>
              Each name links to the project's directory, where its README or
              architecture notes live.
            </p>
            <div className="homelab-projects">
              {groups.map(({ status, projects }) => (
                <Fragment key={status}>
                  <h3 className="homelab-stage">
                    <Stage status={status} />{" "}
                    <span>{number(projects.length)}</span>
                  </h3>
                  <Rows label={STATUS_LABEL[status]}>
                    {projects.map((project) => (
                      <ProjectRow key={project.name} project={project} />
                    ))}
                  </Rows>
                </Fragment>
              ))}
              {retired.length > 0 && (
                <Rows label={STATUS_LABEL.retired}>
                  <Row
                    tag={<Stage status="retired" />}
                    title={count(retired.length, "retired project")}
                  >
                    <p>{cloudHub.body}</p>
                    <Rows label="Retired projects">
                      {retired.map((project) => (
                        <ProjectRow key={project.name} project={project} />
                      ))}
                    </Rows>
                  </Row>
                </Rows>
              )}
            </div>
          </Section>
        </Page>
      </article>
    </Shell>
  );
}
