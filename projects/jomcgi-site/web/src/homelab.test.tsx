import { readFileSync } from "node:fs";
import type {
  FlowEdge,
  FlowGroup,
  FlowNode,
} from "@homelab/design-system-react";
import { act, render } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { HomelabPage } from "./homelab-page";
import { Stage } from "./homelab-stage";
import {
  REPO,
  REVIEWED,
  STALE_AFTER_DAYS,
  STATUS_LABEL,
  allProjects,
  claim,
  containmentIntro,
  homeCluster,
  isStale,
  layout,
  lede,
  limits,
  method,
  nodes,
  paths,
  positions,
  principles,
  reviewAge,
  wholePrinciples,
  type Path,
  type Project,
  type Status,
} from "./homelab-data";
import { render as prerender } from "./prerender";
import { Root } from "./root";

const mount = (projects?: readonly Project[]) =>
  render(
    <Root>
      <HomelabPage projects={projects} />
    </Root>,
  );
/** The part of the page with this id on its head. */
const part = (container: Element, id: string) =>
  container.querySelector(`#${id}`)!.closest("section")!;
const texts = (within: Element, selector: string) =>
  [...within.querySelectorAll(selector)].map((each) => each.textContent);
const stages = Object.keys(STATUS_LABEL) as Status[];
/** The groups of the projects: the stage of the mark, the head and the rows. */
const groupsOf = (container: Element) =>
  [...part(container, "projects").querySelectorAll("h3")].map((head) => ({
    stage: head.querySelector("svg")?.dataset.stage,
    head: head.textContent,
    rows: [...head.nextElementSibling!.children],
  }));
const nameOf = (row: Element) => texts(row, ".row-title")[0];

/** Every sentence the page prints, from its data. */
const sentences = [
  `nodes ${claim}`,
  lede,
  containmentIntro,
  method.body,
  ...layout.map((part) => part.body),
  ...paths.flatMap((path) => [path.title, path.summary]),
  ...principles.flatMap((principle) => [principle.title, principle.body]),
  ...positions.flatMap((position) => [position.who, position.reach]),
  ...limits.map((limit) => limit.text),
  ...allProjects.map((project) => project.what),
];
/** The names of the nodes, and the verbs between them. */
const words = ({ flow }: Path) =>
  (flow as readonly (FlowNode | FlowEdge | FlowGroup)[]).map((step) =>
    "verb" in step ? step.verb : "name" in step ? String(step.name) : "",
  );
const copy = [
  ...sentences,
  ...paths.flatMap(words),
  ...paths.flatMap((path) => path.source),
  ...allProjects.map((project) => project.name),
];

describe("homelab page", () => {
  afterEach(() => vi.useRealTimers());

  it("has one h1 and the four sections of the old addresses", () => {
    const { container } = mount();
    expect(texts(container, "h1")).toEqual(["6 nodes at home"]);
    expect(texts(container, "h1 em")).toEqual(["6 nodes"]);
    const of = (status: Status) =>
      allProjects.filter((project) => project.status === status).length;
    expect(texts(container, "main h2")).toEqual([
      "How it fits",
      "Containing a threat",
      "Method",
      `${of("live")} live projects, ${of("retired")} retired`,
    ]);
    expect(
      [...container.querySelectorAll("main h2")].map(({ id }) => id),
    ).toEqual(["fit", "containment", "method", "projects"]);
  });

  it("has each sentence one time, also in the HTML of the server", () => {
    const page = document.createElement("div");
    page.innerHTML = prerender("homelab.html");
    for (const root of [mount().container, page])
      for (const text of sentences)
        expect(root.textContent!.split(text), text).toHaveLength(2);
  });

  it("counts the nodes and the projects from the data", () => {
    const { container } = mount();
    const numbers = (root: Element) =>
      [...root.querySelectorAll(".homelab-numbers dl > div")].map((each) =>
        texts(each, "dt, dd").join(" "),
      );
    const live = allProjects.filter(({ status }) => status === "live").length;
    expect(numbers(container)).toEqual([
      "Nodes 6 3 k3s servers and 3 k3s agents",
      `Live projects ${live} of ${allProjects.length} listed`,
    ]);

    const [first] = allProjects;
    const project = (status: Status, i: number): Project => ({
      ...{ ...first!, status },
      ...{ name: `${status}-${i}`, path: `projects/${status}-${i}` },
    });
    const other = mount([
      ...[0, 1, 2].map((i) => project("retired", i)),
      project("experiment", 0),
      project("not-deployed", 0),
      project("moving", 0),
      ...[0, 1].map((i) => project("live", i)),
    ]).container;
    expect(numbers(other)[1]).toBe("Live projects 2 of 8 listed");
    const list = part(other, "projects");
    expect(texts(list, "h2")).toEqual(["2 live projects, 3 retired"]);
    expect(
      groupsOf(other).map(({ rows, ...group }) => ({
        ...group,
        names: rows.map(nameOf),
      })),
    ).toEqual([
      { stage: "live", head: "Live 2", names: ["live-0", "live-1"] },
      { stage: "moving", head: "Moving 1", names: ["moving-0"] },
      {
        stage: "not-deployed",
        head: "Not deployed 1",
        names: ["not-deployed-0"],
      },
      { stage: "experiment", head: "Experiment 1", names: ["experiment-0"] },
    ]);
    expect(texts(list.querySelector("details")!, ".row-title")).toEqual([
      ...["3 retired projects", "retired-0", "retired-1", "retired-2"],
    ]);
  });

  it("has no head, no list and no fold for a stage with no project", () => {
    const live = allProjects.filter(({ status }) => status === "live");
    const { container } = mount(live);
    const list = part(container, "projects");
    expect(groupsOf(container).map(({ head }) => head)).toEqual([
      `Live ${live.length}`,
    ]);
    expect(list.querySelectorAll("ul")).toHaveLength(1);
    expect(texts(list, "h2")).toEqual([
      `${live.length} live projects, 0 retired`,
    ]);
    expect(list.querySelector("details")).toBeNull();
  });

  it("has Trips in the group of the projects that are not deployed", () => {
    const { container } = mount();
    const groups = groupsOf(container).filter(({ rows }) =>
      rows.some((row) => nameOf(row) === "trips"),
    );
    expect(groups.map(({ stage }) => stage)).toEqual(["not-deployed"]);
    expect(groups[0]!.head).toMatch(/^Not deployed \d+$/);
  });

  it("lists every project once, in its stage and with a repository link", () => {
    const { container } = mount();
    const list = part(container, "projects");
    const names = allProjects.map((project) => project.name);
    expect(new Set(names).size).toBe(names.length);
    const links = [...list.querySelectorAll("li > a")];
    expect(links).toHaveLength(names.length);
    for (const project of allProjects) {
      expect(Object.keys(STATUS_LABEL)).toContain(project.status);
      expect(project.path).toMatch(/^projects\/[a-z0-9-]+$/);
      const link = links.find(
        (each) => texts(each, ".row-title")[0] === project.name,
      )!;
      expect(link.getAttribute("href")).toBe(
        `${REPO}/tree/${project.ref ?? "main"}/${project.path}`,
      );
      expect(texts(link, ".row-facts")).toEqual([project.what]);
      // The head of the group or the fold says the stage, and the row does not.
      expect(link.querySelector(".row-tag, svg")).toBeNull();
      const place =
        link.closest("details")?.querySelector("summary") ??
        link.closest("ul")!.previousElementSibling!;
      expect(place.querySelector("svg")?.dataset.stage).toBe(project.status);
      expect(place.textContent).toContain(STATUS_LABEL[project.status]);
    }
    const fold = list.querySelector("summary")!;
    expect(texts(fold, ".row-tag")).toEqual(["Retired"]);
    // The groups have the order of the data file.
    for (const { stage, head, rows } of groupsOf(container)) {
      const own = allProjects.filter(({ status }) => status === stage);
      expect(rows.map(nameOf)).toEqual(own.map(({ name }) => name));
      expect(head).toBe(`${STATUS_LABEL[stage as Status]} ${own.length}`);
    }
  });

  it("has a mark of its own for each stage, with the word beside it", () => {
    const drawn = stages.map((status) => {
      const box = document.createElement("div");
      box.innerHTML = renderToStaticMarkup(<Stage status={status} />);
      expect(box.textContent).toBe(STATUS_LABEL[status]);
      const mark = box.firstElementChild!;
      expect(mark.getAttribute("aria-hidden")).toBe("true");
      expect(mark.nextSibling?.textContent).toBe(STATUS_LABEL[status]);
      return mark.innerHTML;
    });
    expect(drawn).toHaveLength(5);
    expect(new Set(drawn).size).toBe(5);
  });

  it("draws each path as a flow, with a verb on each edge", () => {
    const { container } = mount();
    const lists = [...container.querySelectorAll("figure > ol")];
    expect(lists).toHaveLength(paths.length);
    lists.forEach((list, index) => {
      const path = paths[index]!;
      expect(texts(list, ".node-name, .edge")).toEqual(words(path));
      for (const word of words(path)) expect(word).not.toBe("");
      expect(list.querySelectorAll(".edge")).toHaveLength(
        (words(path).length - 1) / 2,
      );
      expect(list.querySelectorAll('[data-role="focal"]')).toHaveLength(1);
    });
  });

  it("puts each principle beside a node of its flow or under the table", () => {
    const { container } = mount();
    container.querySelectorAll("figure").forEach((figure, index) => {
      const { principles: ids } = paths[index]!;
      const numbers = ids.map((_, i) => String(i + 1));
      expect(numbers).not.toEqual([]);
      expect(texts(figure, "ol .node-no")).toEqual(numbers);
      expect(texts(figure, "table .node-no")).toEqual(numbers);
      expect(texts(figure, "td b")).toEqual(
        ids.map((id) => principles.find((each) => each.id === id)!.title),
      );
    });
    expect(
      [...paths.flatMap((path) => path.principles), ...wholePrinciples].sort(),
    ).toEqual(principles.map(({ id }) => id).sort());
    const heads = [...part(container, "containment").querySelectorAll("h3")];
    expect(
      heads.map((head) => [
        head.textContent,
        head.nextElementSibling!.textContent,
      ]),
    ).toEqual(
      wholePrinciples.map((id) => {
        const { title, body } = principles.find((each) => each.id === id)!;
        return [title, body];
      }),
    );
    expect(heads.map((head) => head.textContent)).toEqual([
      "Nothing listens openly",
      "Operators get short, narrow credentials",
      "Recovery is part of the design",
    ]);
  });

  it("shows the reach of each position in one table", () => {
    const { container } = mount();
    const table = part(container, "containment").querySelector("table")!;
    expect(texts(table, "caption")).toEqual([
      "How far each position can reach By design. These are claims about the design, not test results.",
    ]);
    expect(texts(table, "thead th")).toEqual(["Position", "Reach by design"]);
    expect(texts(table, "tbody :is(th, td)")).toEqual(
      positions.flatMap(({ who, reach }) => [who, reach]),
    );
  });

  it("states what the design does not cover", () => {
    const { container } = mount();
    const note = part(container, "containment").querySelector("aside")!;
    expect(texts(note, "strong")).toEqual(["What this does not cover"]);
    for (const limit of limits) expect(note.textContent).toContain(limit.text);
  });

  it("claims no freshness in the built HTML, and warns after 90 days", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(Date.parse(`${REVIEWED}T12:00:00Z`));
    const { container, unmount } = mount();
    await act(async () => {});
    expect(container.querySelector(".homelab-stale")).toBeNull();
    unmount();

    vi.setSystemTime(
      Date.parse(`${REVIEWED}T12:00:00Z`) +
        (STALE_AFTER_DAYS + 30) * 86_400_000,
    );
    const later = mount();
    await act(async () => {});
    expect(
      later.container.querySelector(".homelab-stale")?.textContent,
    ).toMatch(/last reviewed 120 days ago/);
  });
});

describe("homelab data against the repository", () => {
  // Bazel writes both lists from the tree (//projects:project_directories and
  // //:document_paths), one path on each line.
  const lines = (path: string) =>
    readFileSync(path, "utf8").split("\n").filter(Boolean);
  const directories = lines("../../project-directories.txt");
  const documents = lines("../../../document-paths.txt");

  /** Directories of projects/ that the page leaves out, each with its reason. */
  const NOT_LISTED: Record<string, string> = {
    shared:
      "Libraries and assets of the other projects, and no project itself.",
  };

  it("lists each directory of projects/, or gives a reason", () => {
    expect(directories).toContain("jomcgi-site");
    const onMain = allProjects
      .filter((project) => !project.ref)
      .map((project) => project.path.replace("projects/", ""));
    expect(
      [...onMain, ...Object.keys(NOT_LISTED)].sort(),
      "Each directory of projects/ needs a row in homelab-data.ts, or a reason in NOT_LISTED of this test.",
    ).toEqual(directories);
  });

  it("names sources that exist", () => {
    expect(documents).toContain("docs/THREAT-MODEL.md");
    const known = new Set([
      ...documents,
      ...directories.map((name) => `projects/${name}`),
    ]);
    const statements = [
      nodes,
      ...layout,
      ...paths,
      ...principles,
      ...positions,
      ...limits,
      method,
      ...method.links,
    ];
    for (const { source } of statements) {
      expect(source.length).toBeGreaterThan(0);
      for (const path of source) expect(known, path).toContain(path);
    }
    for (const link of method.links)
      expect(link.href).toBe(`${REPO}/blob/main/${link.source[0]}`);
  });
});

describe("the count of the nodes", () => {
  it("agrees with the script that starts the nodes of the cluster", () => {
    // Bazel copies the script to this name.
    const path = "projects/home-cluster/nodes/bootstrap-nodes.sh";
    const script = readFileSync("cluster-node-lists.sh", "utf8");
    /** The names in the default of a variable of the script. */
    const names = (variable: string) => {
      const list = script.match(
        new RegExp(`\\$\\{${variable}:?-([^}]+)\\}`),
      )?.[1];
      if (!list)
        throw new Error(
          `This test finds no default list for ${variable} in ${path}. Change the pattern in projects/jomcgi-site/web/src/homelab.test.tsx to the new form of the script.`,
        );
      return list.trim().split(/\s+/);
    };
    const servers = [...names("FIRST"), ...names("JOINERS")];
    const agents = [...names("AGENTS"), ...names("STORAGE_NODES")];
    expect(
      { servers: servers.length, agents: agents.length },
      `The node lists of ${path} and \`nodes\` in projects/jomcgi-site/web/src/homelab-data.ts differ. Change \`nodes\` and the sentence about the home cluster there.`,
    ).toEqual({ servers: nodes.servers, agents: nodes.agents });
    expect(
      new Set([...servers, ...agents]).size,
      `A node is two times in the node lists of ${path}.`,
    ).toBe(nodes.servers + nodes.agents);
  });

  it("agrees with the sentence about the home cluster", () => {
    const word = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven"];
    expect(homeCluster.body).toMatch(
      new RegExp(
        `^${word[nodes.servers]} k3s servers and ${word[nodes.agents]!.toLowerCase()} k3s agents `,
      ),
    );
  });
});

describe("review age", () => {
  const day = 86_400_000;
  it("counts whole days and never goes negative", () => {
    const at = Date.parse("2026-11-24T00:00:00Z");
    expect(reviewAge("2026-11-24", at + 3.9 * day)).toBe(3);
    expect(reviewAge("2026-11-24", at - 5 * day)).toBe(0);
  });
  // No test reads the clock: it would fail on unrelated pull requests
  // (../../README.md). The page itself shows a notice after the limit.
  it("holds the day of the last review", () => {
    const at = Date.parse(REVIEWED);
    expect(new Date(at).toISOString().slice(0, 10)).toBe(REVIEWED);
    expect(isStale(REVIEWED, at + STALE_AFTER_DAYS * day)).toBe(false);
    expect(isStale(REVIEWED, at + (STALE_AFTER_DAYS + 1) * day)).toBe(true);
  });
  it("is stale only after the limit", () => {
    const at = Date.parse("2026-11-24T00:00:00Z");
    expect(isStale("2026-11-24", at + STALE_AFTER_DAYS * day)).toBe(false);
    expect(isStale("2026-11-24", at + (STALE_AFTER_DAYS + 1) * day)).toBe(true);
  });
});

describe("homelab copy", () => {
  // The markers public_content.py rejects in the repository's public docs.
  const internal: [string, RegExp][] = [
    ["in-cluster hostname", /\.svc\.cluster\.local/],
    ["op:// reference", /op:\/\//],
    ["vault item path", /vaults\/[\w-]+\/items\//],
    [
      "private address",
      /\b(?:10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])|192\.168)(?:\.\d{1,3}){2}\b/,
    ],
    ["node name", /\bnode-\d+\b/],
    ["brick name", /\bbrick-\d+\b/],
    ["S3 URI", /\bs3:\/\//],
    [".internal hostname", /\b[\w-]+(?:\.[\w-]+)*\.internal\b(?!\.\w)/],
  ];

  it.each(internal)("holds no %s", (_label, pattern) => {
    for (const text of copy) expect(text).not.toMatch(pattern);
  });

  it("holds no tracker ids, em-dashes or banned phrases", () => {
    for (const text of copy) {
      expect(text).not.toMatch(/\bHOME-\d+\b/);
      expect(text).not.toContain("—");
      expect(text.toLowerCase()).not.toContain("load-bearing");
    }
  });
});
