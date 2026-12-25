// What the frame of a widget reaches, in headless Chromium on the pinned host
// (ARCHITECTURE.md, "Member rules"). `startEdge` adds the headers of a person
// and no policy, so these tests prove what the pod alone holds. The live edge
// adds its own policy header on top.
import assert from "node:assert/strict";
import dgram from "node:dgram";
import { EventEmitter, once } from "node:events";
import { readFileSync } from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  PickerList,
  until,
  withAbortSignal,
  Workspace,
} from "@earendil-works/pi-roam/v1";
import { WidgetKind } from "@earendil-works/pi-roam/v1/html-widgets";
import {
  ADMIN,
  asAdmin,
  defer,
  edgeHeaders,
  openPage,
  SIGN_IN,
  signIn,
  startHost,
  tempDir,
} from "./testhost.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const GROUP = "discord-alpha";
const ann = edgeHeaders({ user: "ann", groups: [GROUP] });

// A wait for an event fails after this time. It is no part of a rule.
const WAIT_MS = 30_000;

// The channels that a widget tries. A form and a new address take the frame
// away from its page, so each of these two has a widget of its own.
const LOADS =
  "fetch xhr eventsource beacon image script stylesheet font prefetch".split(
    " ",
  );
const REFUSED = [...LOADS, "websocket", "frame", "link", "popup"];
const LEAVES = ["form", "location"];
// This build of Chromium opens no connection for a preconnect, also without a
// policy. The widget tries it, but these tests cannot show that it is refused.
const TRIED = [...REFUSED, "webrtc", "preconnect"];

// Runs in the widget. Each channel has a host name of its own, which the
// outside server reads.
function tryChannels({ names, run, port, stun }) {
  const add = (tag, properties) => {
    const element = Object.assign(document.createElement(tag), properties);
    document.body.append(element);
    return element;
  };
  const channels = {
    fetch: (url) => fetch(url, { mode: "no-cors" }),
    xhr(url) {
      const request = new XMLHttpRequest();
      request.open("GET", url);
      request.send();
    },
    websocket: (url) => new WebSocket(url.replace("https:", "wss:")),
    eventsource: (url) => new EventSource(url),
    beacon: (url) => navigator.sendBeacon(url, "x"),
    image: (src) => add("img", { src }),
    script: (src) => add("script", { src }),
    stylesheet: (href) => add("link", { rel: "stylesheet", href }),
    font: (url) => new FontFace("Outside", `url(${url})`).load(),
    frame: (src) => add("iframe", { src }),
    prefetch: (href) => add("link", { rel: "prefetch", href }),
    preconnect: (href) => add("link", { rel: "preconnect", href }),
    link: (href) => add("a", { href, target: "_blank" }).click(),
    popup: (url) => window.open(url),
    async webrtc() {
      const peer = new RTCPeerConnection({ iceServers: [{ urls: stun }] });
      globalThis.peer = peer;
      peer.createDataChannel("x");
      await peer.setLocalDescription(await peer.createOffer());
    },
    form: (action) => add("form", { action, method: "post" }).submit(),
    location: (url) => location.assign(url),
  };
  for (const name of names) {
    const url = `https://${name}.${run}.outside.test:${port}/`;
    // A refused channel can throw. The tests read the browser's own message.
    Promise.try(channels[name], url).catch(() => {});
  }
}
const OUTSIDE = /([a-z]+)\.([a-z]+)\.outside\.test/;

// The channels seen for each run, and a wait for the ones that must come.
class Seen extends EventEmitter {
  #channels = new Map();
  of(run) {
    return [...(this.#channels.get(run) ?? [])].sort();
  }
  add(run, channel) {
    this.#channels.set(run, new Set(this.of(run)).add(channel));
    this.emit("seen");
  }
  async all(run, wanted) {
    const signal = AbortSignal.timeout(WAIT_MS);
    const missing = () => wanted.filter((name) => !this.of(run).includes(name));
    while (missing().length > 0) {
      await once(this, "seen", { signal }).catch(() =>
        assert.fail(`${run}: no sign of ${missing()} after ${WAIT_MS} ms`),
      );
    }
  }
}

async function listen(t, server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  defer(t, () => {
    server.closeAllConnections?.();
    server.close();
  });
  return server.address().port;
}

// The outside origin. It counts a connection when the first bytes name the
// host, so a TLS greeting is enough. For WebRTC it counts each UDP packet.
async function startOutside(t) {
  const arrived = new Seen();
  const server = net.createServer((socket) => {
    let start = "";
    socket.on("error", () => {});
    socket.setEncoding("latin1").on("data", (chunk) => {
      start += chunk;
      const [, channel, run] = OUTSIDE.exec(start) ?? [];
      if (!run) return;
      arrived.add(run, channel);
      socket.destroy();
    });
  });
  const port = await listen(t, server);
  const htmlFor = async (names, run) => {
    const socket = dgram.createSocket("udp4");
    socket.on("message", () => arrived.add(run, "webrtc"));
    socket.bind(0, "127.0.0.1");
    await once(socket, "listening");
    defer(t, () => socket.close());
    const stun = `stun:127.0.0.1:${socket.address().port}`;
    const input = JSON.stringify({ names, run, port, stun });
    return `<!doctype html><body><script>(${tryChannels})(${input})</script>`;
  };
  return { arrived, htmlFor };
}

// Stands in for the edge: adds the headers of a person who signed in. The
// policy of the host's page names its public origin, which is this server
// here. `hold` keeps back what the pages send, until `release`.
async function startEdge(t, port, person) {
  const forward = (req) => {
    const headers = { ...req.headers, ...person };
    if (!req.headers.origin) delete headers.origin;
    const { method, url } = req;
    const target = { host: "127.0.0.1", port, method, path: url, headers };
    return http.request(target);
  };
  const server = http.createServer((req, res) => {
    const upstream = forward(req);
    upstream.on("error", () => res.destroy());
    upstream.on("response", (answer) => {
      const headers = { ...answer.headers };
      const policy = "content-security-policy";
      headers[policy] &&= headers[policy].replaceAll(person.origin, origin);
      res.writeHead(answer.statusCode, headers);
      answer.pipe(res);
    });
    req.pipe(upstream);
  });
  const links = [];
  server.on("upgrade", (req, socket) => {
    const upstream = forward(req);
    const refuse = () => socket.destroy();
    upstream.on("error", refuse).on("response", refuse);
    upstream.on("upgrade", ({ headers }, host, head) => {
      const lines = Object.entries(headers).map(([k, v]) => `${k}: ${v}\r\n`);
      socket.write(`HTTP/1.1 101 Upgrade\r\n${lines.join("")}\r\n`);
      socket.write(head);
      socket.pipe(host).pipe(socket);
      host.on("error", refuse).on("close", refuse);
      socket.on("error", refuse).on("close", () => host.destroy());
      defer(t, refuse);
      links.push([socket, host]);
    });
    upstream.end();
  });
  const origin = `http://127.0.0.1:${await listen(t, server)}`;
  return {
    origin,
    hold: () => links.forEach(([socket, host]) => socket.unpipe(host)),
    release: () => links.forEach(([socket, host]) => socket.pipe(host)),
  };
}

// The browser of the page check library, with other arguments. The library
// turns WebRTC off, and here it is one of the channels.
async function startBrowser(t) {
  const library = path.join(here, "../shared/design-system/check/browser.mjs");
  const require = createRequire(library);
  const { chromium } = require("playwright-core");
  const archive = require.resolve("@sparticuz/chromium");
  const { default: chrome, inflate } = await import(archive);
  await inflate(path.join(path.dirname(archive), "../bin/al2023.tar.br"));
  const browser = await chromium.launch({
    executablePath: await chrome.executablePath(),
    env: {
      ...process.env,
      LD_LIBRARY_PATH: path.join(os.tmpdir(), "al2023/lib"),
    },
    args: [
      "--host-resolver-rules=MAP *.outside.test 127.0.0.1",
      // The executor of a test can have no other network interface.
      "--allow-loopback-in-peer-connection",
    ],
    timeout: WAIT_MS,
  });
  defer(t, () => browser.close());
  return browser;
}

test("the frame of a widget on the pinned host", async (t) => {
  const dataRoot = path.join(tempDir(t), "roam");
  const { port } = await startHost(t, dataRoot, {
    PI_ROAM_ALLOWED_GROUPS: GROUP,
  });
  // The host knows the group after the first sign-in that names it.
  await signIn(port, ann);
  const { arrived, htmlFor } = await startOutside(t);
  const htmls = {
    tried: await htmlFor(TRIED, "widget"),
    form: await htmlFor(["form"], "widget"),
    location: await htmlFor(["location"], "widget"),
    encoded: await htmlFor(TRIED, "encoded"),
    blank: "<p>1</p>",
    proof: readFileSync(
      path.join(here, "fixtures/r0-survey-widget.html"),
      "utf8",
    ),
  };
  const { workspace, things } = await asAdmin(port, async (ctx) => {
    const pi = await ctx.get(Workspace, { workspace: "" });
    const { workspace } = await pi.makeWorkspace(
      { kind: "pi.coding.project", name: GROUP, input: { folder: dataRoot } },
      ctx,
    );
    const place = await ctx.get(Workspace, { workspace });
    const { list } = await ctx.get(PickerList, {
      workspace,
      purpose: "people",
    });
    const limit = withAbortSignal(AbortSignal.timeout(WAIT_MS), ctx);
    const { rows } = await until(list, (value) => value !== undefined, limit);
    const { party } = rows.find(({ name }) => name === GROUP);
    await place.setRole({ party, role: "viewer" }, ctx);
    const things = {};
    for (const [name, html] of Object.entries(htmls)) {
      const thing = { kind: WidgetKind.name, name, input: { html } };
      things[name] = (await place.makeThing(thing, ctx)).thing;
    }
    return { workspace, things };
  });

  const browser = await startBrowser(t);
  // What the browser says that it refused.
  const refused = new Seen();
  const newPage = async () => {
    const page = await (await browser.newContext()).newPage();
    page.on("console", (message) => {
      const text = message.text();
      const [, channel, run] = OUTSIDE.exec(text) ?? [];
      if (run && /^Blocked | violates /.test(text)) refused.add(run, channel);
    });
    return page;
  };
  // Signs in and opens the page of a widget, as a link to it does.
  const openWidget = async (edge, thing) => {
    const page = await newPage();
    const route = encodeURIComponent(`/at/w/${workspace}/t/${thing}`);
    await page.goto(`${edge.origin}${SIGN_IN}#route=${route}`);
    const element = await page.waitForSelector("iframe", { timeout: WAIT_MS });
    return { page, frame: await element.contentFrame() };
  };
  const edge = await startEdge(t, port, ann);

  await t.test("reaches an outside origin by WebRTC only", async (t) => {
    const pages = [];
    for (const name of ["tried", ...LEAVES]) {
      pages.push((await openWidget(edge, things[name])).page);
    }
    await refused.all("widget", [...REFUSED, ...LEAVES]);
    // GAP (HOME-2626): the policy header does not stop a peer connection. A
    // data channel to an outside peer can carry what the widget holds.
    await arrived.all("widget", ["webrtc"]);

    // The same script in a page without a policy: the outside server sees each
    // channel, so it would see one from the widget too.
    for (const names of [TRIED, ...LEAVES.map((name) => [name])]) {
      const html = await htmlFor(names, "control");
      const server = http.createServer((_, res) => {
        res.writeHead(200, { "content-type": "text/html" });
        res.end(html);
      });
      const url = `http://127.0.0.1:${await listen(t, server)}/`;
      // The new address can end the load of the page before `goto` does.
      await (await newPage()).goto(url, { waitUntil: "commit" });
    }
    await arrived.all("control", [...REFUSED, ...LEAVES, "webrtc"]);

    assert.deepEqual(arrived.of("widget"), ["webrtc"]);
    for (const frame of pages.flatMap((page) => page.frames())) {
      assert.doesNotMatch(frame.url(), OUTSIDE);
    }
  });

  await t.test("asked for with an encoded letter in its path", async (t) => {
    const { token, run, socket } = await openPage(port, ann);
    defer(t, () => socket.terminate());
    const at = { workspace, thing: things.encoded };
    const { url } = await run(async (ctx) =>
      (await ctx.get(WidgetKind.contract, at)).frame({}, ctx),
    );
    const encoded = url.replace("/frame/", "/%66rame/");
    const [bare] = encoded.split("?");
    const answerIn = async (edge, src) => {
      const { page } = await openWidget(edge, things.blank);
      const answer = page.waitForResponse(
        (response) => response.url().includes("/%66rame/"),
        { timeout: WAIT_MS },
      );
      await page.evaluate((src) => {
        const frame = document.createElement("iframe");
        frame.sandbox = "allow-scripts allow-modals";
        frame.src = src;
        document.body.append(frame);
      }, src);
      return (await answer).status();
    };
    // GAP (HOME-2618): the proxy passes this path. The host refuses it, because
    // the one-time address of a frame is good for its exact path only.
    assert.equal(await answerIn(edge, encoded), 401);
    assert.deepEqual(arrived.of("encoded"), []);

    // GAP (HOME-2618): with the token of the person in a header, the host gives
    // the frame, and the proxy leaves the looser policy of the host on it. No
    // browser sends that header for a frame, so the edge of this test adds it.
    const authorization = `Bearer ${token}`;
    const tokenEdge = await startEdge(t, port, { ...ann, authorization });
    assert.equal(await answerIn(tokenEdge, bare), 200);
    await arrived.all("encoded", [...LOADS, "webrtc"]);
    const still = ["frame", "link", "popup", "websocket"];
    await refused.all("encoded", still);
    assert.deepEqual(refused.of("encoded"), still);
  });

  await t.test("keeps two votes of the same moment", async (t) => {
    const edges = [edge, await startEdge(t, port, ADMIN)];
    const frames = [];
    for (const one of edges) {
      frames.push((await openWidget(one, things.proof)).frame);
    }
    const show = async (id, text) => {
      for (const frame of frames) {
        const shows = ([id, text]) =>
          document.getElementById(id).textContent === text;
        await frame
          .waitForFunction(shows, [id, text], { timeout: WAIT_MS })
          .catch(async () =>
            assert.equal(await frame.locator(`#${id}`).textContent(), text),
          );
      }
    };
    await show("presence", "Presence: 2 viewers");
    // Each page makes its change before it knows of the other one.
    for (const one of edges) one.hold();
    for (const frame of frames) await frame.click('[data-option="survey"]');
    await show("sync-state", "Sync: Pending (1)");
    await show("headline", "1 vote across 2 options");
    for (const one of edges) one.release();
    await show("headline", "2 votes across 2 options");
  });
});
