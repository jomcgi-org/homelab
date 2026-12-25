// The rules that must hold on the pinned host before the group of a Discord
// server gets access (ARCHITECTURE.md, "Member rules"). A comment with "GAP"
// marks a line where the host permits more than the decided target: a member
// changes the state of widgets in the workspace of their own server, and does
// nothing else. The test then asserts what the host does today.
import assert from "node:assert/strict";
import path from "node:path";
import test from "node:test";
import {
  Group,
  InviteLinks,
  Me,
  Person,
  PickerList,
  RolePlaces,
  ShareList,
  ThingsList,
  until,
  withAbortSignal,
  Workspace,
} from "@earendil-works/pi-roam/v1";
import { WidgetKind } from "@earendil-works/pi-roam/v1/html-widgets";
import { McpServerKind } from "@earendil-works/pi-roam/v1/mcp";
import {
  AgentConversation,
  SessionWorkspace,
} from "@earendil-works/pi-roam/v1/sessions";
import { MySignIns, PeopleSignIns } from "@earendil-works/pi-roam/v1/sign-in";
import {
  ADMIN,
  defer,
  edgeHeaders,
  openPage,
  openSocket,
  request,
  serverCommand,
  SIGN_IN,
  signIn,
  startHost,
  tempDir,
} from "./testhost.mjs";

const ALPHA = "discord-alpha";
const BETA = "discord-beta";
const member = (user, ...groups) => edgeHeaders({ user, groups });
const ann = member("ann", ALPHA);
const ben = member("ben", ALPHA);
const cat = member("cat", BETA);
const dan = member("dan", ALPHA, BETA);

// A wait for an event fails after this time. It is no part of a rule.
const WAIT_MS = 30_000;
// An ended sign-in closes its connections within this time. A hosted run
// measured 3 to 49 ms.
const CLOSE_MS = 5_000;

const waitFor = (source, done, ctx) =>
  until(source, done, withAbortSignal(AbortSignal.timeout(WAIT_MS), ctx));
const rowsOf = async (list, ctx) =>
  (await waitFor(list, (value) => value !== undefined, ctx)).rows;
const closed = (socket, ms) =>
  new Promise((resolve, reject) => {
    const late = new Error(`the connection is still open after ${ms} ms`);
    const timer = setTimeout(reject, ms, late);
    socket.once("close", () => {
      clearTimeout(timer);
      resolve();
    });
  });
const forbidden = (work) => assert.rejects(work, { code: "forbidden" });

const placeOf = (ctx, { workspace }) => ctx.get(Workspace, { workspace });
const groupOf = (ctx, { party }) => ctx.get(Group, { group: party.group });
const widgetOf = (ctx, { workspace, thing }) =>
  ctx.get(WidgetKind.contract, { workspace, thing });
const setKey = (page, at, key, value) =>
  page.run(async (ctx) => {
    const widget = await widgetOf(ctx, at);
    await widget.changeState({ ops: [["s", [key], value]] }, ctx);
  });

const makeWidget = (place, ctx) =>
  place.makeThing(
    { kind: WidgetKind.name, name: "Board", input: { html: "<p>1</p>" } },
    ctx,
  );

// Makes the workspace of one server, with a widget, and gives the group of the
// server its one role there. The host knows a group from the first sign-in
// that names it.
async function makeServerWorkspace(ctx, folder, group, role = "viewer") {
  const pi = await ctx.get(Workspace, { workspace: "" });
  const { workspace } = await pi.makeWorkspace(
    { kind: "pi.coding.project", name: group, input: { folder } },
    ctx,
  );
  const place = await placeOf(ctx, { workspace });
  const picker = await ctx.get(PickerList, { workspace, purpose: "people" });
  const parties = await rowsOf(picker.list, ctx);
  const { party } = parties.find(({ name }) => name === group);
  await place.setRole({ party, role }, ctx);
  const { thing } = await makeWidget(place, ctx);
  return { workspace, thing, party };
}

test("the member rules on the pinned host", async (t) => {
  const dataRoot = path.join(tempDir(t), "roam");
  const { port } = await startHost(t, dataRoot, {
    PI_ROAM_ALLOWED_GROUPS: [ALPHA, BETA].join(),
  });
  const open = async (headers, token) => {
    const page = await openPage(port, headers, token);
    defer(t, () => page.socket.terminate());
    return page;
  };
  const annPage = await open(ann);
  const benPage = await open(ben);
  const catPage = await open(cat);
  const adminPage = await open(ADMIN);
  const { alpha, beta, session } = await adminPage.run(async (ctx) => {
    const alpha = await makeServerWorkspace(ctx, dataRoot, ALPHA);
    const beta = await makeServerWorkspace(ctx, dataRoot, BETA);
    const place = await placeOf(ctx, alpha);
    const { workspace } = await place.makeWorkspace(
      { kind: SessionWorkspace.name, name: "Talk", input: { model: null } },
      ctx,
    );
    const inside = await placeOf(ctx, { workspace });
    const { thing } = await makeWidget(inside, ctx);
    return { alpha, beta, session: { workspace, thing } };
  });
  const personOf = (page) =>
    page.run(async (ctx) => (await ctx.get(Me, {})).me.value.person);

  await t.test("a change by one member appears for another", async () => {
    await benPage.run(async (ctx) => {
      const { widgetState } = await widgetOf(ctx, alpha);
      const shows = (count) =>
        waitFor(widgetState, ({ value }) => value.count === count, ctx);
      const first = shows(1);
      await setKey(annPage, alpha, "count", 1);
      await first;

      const gone = closed(benPage.socket, WAIT_MS);
      benPage.socket.terminate();
      await gone;
      await setKey(annPage, alpha, "count", 2);
      assert.equal(widgetState.value.value.count, 1);
      benPage.connect();
      await shows(2);
    });
  });

  await t.test("a member of another server has no access", async (t) => {
    const annId = await personOf(annPage);
    await catPage.run(async (ctx) => {
      await t.test("lists only their own workspace", async () => {
        const pi = await ctx.get(Workspace, { workspace: "" });
        const below = await rowsOf(pi.children, ctx);
        assert.deepEqual(
          below.map(({ name }) => name),
          [BETA],
        );
        const scope = { under: "", kind: "", containers: false, makes: "" };
        const places = await ctx.get(RolePlaces, { ...scope, activity: false });
        assert.deepEqual(
          (await rowsOf(places.list, ctx)).map(({ name }) => name),
          [BETA],
        );
      });
      await t.test("opens, reads and changes nothing", async () => {
        const refusal = (workspace) =>
          placeOf(ctx, { workspace }).then(
            () => assert.fail(`opened ${workspace}`),
            ({ code, message }) => ({ code, message }),
          );
        const answer = await refusal(alpha.workspace);
        assert.equal(answer.code, "forbidden");
        assert.deepEqual(answer, await refusal("no-such-workspace"));
        await forbidden(widgetOf(ctx, alpha));
        await forbidden(widgetOf(ctx, session));
        const { workspace } = alpha;
        await forbidden(ctx.get(ThingsList, { workspace, kind: "", from: "" }));
      });
      await t.test("sees none of its people", async () => {
        const { workspace } = alpha;
        await forbidden(ctx.get(ShareList, { workspace, thing: "" }));
        await forbidden(groupOf(ctx, alpha));
        await forbidden(ctx.get(Person, { person: annId }));
      });
    });
    await t.test("gets no frame of its widget", async () => {
      const frame = async ({ workspace, thing }) => {
        const url = `/x/pi.html-widgets/frame/${workspace}/${thing}/1`;
        const authorization = `Bearer ${catPage.token}`;
        return (await request(port, "GET", url, { ...cat, authorization }))
          .status;
      };
      assert.equal(await frame(beta), 200);
      assert.equal(await frame(alpha), 403);
    });
  });

  await t.test("the rights of a member", async (t) => {
    const workspaceGives = (name) => async (ctx) =>
      (await placeOf(ctx, alpha)).granted.has(name);
    const widgetGives = (name) => async (ctx) =>
      (await widgetOf(ctx, alpha)).granted.has(name);
    const agentGives = (name) => async (ctx) => {
      const talk = { session: session.workspace, conversation: "1" };
      return (await ctx.get(AgentConversation, talk)).granted.has(name);
    };
    const things = async (ctx) => {
      const { workspace } = alpha;
      const scope = { workspace, kind: "", from: "" };
      return rowsOf((await ctx.get(ThingsList, scope)).list, ctx);
    };
    const mcpServer = async (ctx) => {
      const rows = await things(ctx);
      const { thing } = rows.find(({ kind }) => kind === McpServerKind.name);
      return ctx.get(McpServerKind.contract, {
        workspace: alpha.workspace,
        thing,
      });
    };

    for (const [right, expected, has] of [
      ["change the state of a widget", true, widgetGives("changeState")],
      ["write the HTML of a widget", false, widgetGives("writeVersion")],
      [
        "run code in the open widget of another person",
        false,
        widgetGives("run"),
      ],
      ["make a workspace", false, workspaceGives("makeWorkspace")],
      ["make a thing", false, workspaceGives("makeThing")],
      ["delete a thing", false, workspaceGives("removeThing")],
      ["rename the workspace", false, workspaceGives("setName")],
      ["change a setting", false, workspaceGives("setShowsThings")],
      ["give a role", false, workspaceGives("setRole")],
      ["make an invite", false, workspaceGives("invite")],
      [
        "make any kind, an agent session included",
        false,
        async (ctx) => (await placeOf(ctx, alpha)).makes.value.length > 0,
      ],
      ["write to an agent, which calls a model", false, agentGives("submit")],
      [
        "do more than read with a thing of the host",
        false,
        async (ctx) =>
          (await things(ctx)).some(({ ticks }) => ticks.join() !== "read"),
      ],
      [
        "call a tool of an MCP server",
        false,
        async (ctx) => (await mcpServer(ctx)).granted.has("call"),
      ],
      // Controlled by workspace setting (HOME-2620#comment-37763): turn
      // "Inherit things" off on server workspaces to hide the MCP server.
      [
        "read the tool list of an MCP server",
        true,
        async (ctx) => (await mcpServer(ctx)).granted.has("tools"),
      ],
      // Operational rule (HOME-2620#comment-37763): keep admin agent sessions
      // outside shared server workspaces.
      ["read what others said to an agent", true, agentGives("entries")],
      // Accepted Pi Roam 1.11.0 Viewer limit (HOME-2620#comment-37763).
      [
        "read the list of people of the workspace",
        true,
        async (ctx) => {
          const at = { workspace: alpha.workspace, thing: "" };
          const { list } = await ctx.get(ShareList, at);
          return (await rowsOf(list, ctx)).some(({ owner }) => owner);
        },
      ],
      // Accepted Pi Roam 1.11.0 Viewer limit (HOME-2620#comment-37763).
      [
        "read the members of their own group",
        true,
        async (ctx) => {
          const { members } = await groupOf(ctx, alpha);
          return (await rowsOf(members, ctx)).some(
            ({ name }) => name === "ben",
          );
        },
      ],
    ]) {
      await t.test(`${expected ? "may" : "may not"} ${right}`, async () => {
        assert.equal(await annPage.run(has), expected);
      });
    }

    await t.test("may not send from a widget to an agent", async () => {
      await annPage.run(async (ctx) => {
        const widget = await widgetOf(ctx, session);
        const value = { version: 1, json: '"hello"', requestId: "r-1" };
        await forbidden(widget.send(value, ctx));
      });
    });

    await t.test("may take the name of another person", async () => {
      // Accepted Pi Roam 1.11.0 Viewer limit (HOME-2620#comment-37763): the
      // host grants self-rename and the next sign-in keeps it.
      const person = await personOf(benPage);
      await benPage.run(async (ctx) => {
        const self = await ctx.get(Person, { person });
        await self.renamePerson({ name: "Admin" }, ctx);
      });
      const again = await open(ben);
      await again.run(async (ctx) => {
        assert.equal((await ctx.get(Me, {})).me.value.name, "Admin");
      });
    });

    await t.test("may not redeem a device link", async () => {
      const { url } = await annPage.run(async (ctx) => {
        const origin = ann.origin;
        return (await ctx.get(MySignIns, {})).linkDevice({ origin }, ctx);
      });
      const link = new URL(url);
      for (const method of ["GET", "POST"]) {
        const res = await request(
          port,
          method,
          link.pathname,
          ann,
          method === "POST" ? { token: link.hash.slice(1) } : undefined,
        );
        assert.deepEqual(res, {
          status: 403,
          body: "Device links are disabled on this Pi Roam host.\n",
        });
      }
      assert.equal(
        (
          await request(port, "POST", "/_pi-roam/sign-in/%6cink/", ann, {
            token: link.hash.slice(1),
          })
        ).status,
        400,
      );
    });

    await t.test("a setting hides the MCP server", async () => {
      await adminPage.run(async (ctx) =>
        (await placeOf(ctx, alpha)).setShowsThings({ shown: false }, ctx),
      );
      await annPage.run(async (ctx) => {
        const kinds = (await things(ctx)).map(({ kind }) => kind);
        assert.ok(kinds.includes(WidgetKind.name));
        assert.ok(!kinds.includes(McpServerKind.name));
      });
      await setKey(annPage, alpha, "count", 3);
    });

    await t.test("Participant, the next role, permits more", async () => {
      const { party } = beta;
      await adminPage.run(async (ctx) =>
        (await placeOf(ctx, beta)).setRole({ party, role: "participant" }, ctx),
      );
      await catPage.run(async (ctx) => {
        const { granted } = await widgetOf(ctx, beta);
        assert.ok(granted.has("writeVersion") && granted.has("run"));
      });
    });
  });

  await t.test("removal ends the session", async (t) => {
    const tokenStatus = async (headers, token) => {
      const authorization = `Bearer ${token}`;
      const path = "/_pi-roam/signed-in";
      return (await request(port, "GET", path, { ...headers, authorization }))
        .status;
    };
    const refusedSignIn = async (headers) => {
      const { status, body } = await request(port, "POST", SIGN_IN, headers);
      assert.deepEqual([status, body], [403, '{"refused":"no-access"}']);
    };
    const annGone = member("ann");

    await t.test("a request without a group has no access", async () => {
      // GAP: the edge sends the groups only with a new request. A connection
      // that is open when the group goes keeps its rights until the person makes
      // a request with a token. `revoke-authentik` closes it.
      await refusedSignIn(annGone);
      await setKey(annPage, alpha, "after", 1);

      // The first request with the token takes the groups from that connection.
      assert.equal(await tokenStatus(annGone, annPage.token), 401);
      await forbidden(setKey(annPage, alpha, "after", 2));
      await closed(openSocket(port, annGone, annPage.token), WAIT_MS);

      // The token itself lives on, for a person who gets the group back.
      assert.equal(await tokenStatus(ann, annPage.token), 200);
      await setKey(annPage, alpha, "after", 3);
    });

    await t.test("the URL of a frame serves only its own person", async () => {
      // A page opens a frame with a URL that has a token for one use.
      const frameStatus = (headers) =>
        annPage.run(async (ctx) => {
          const widget = await widgetOf(ctx, alpha);
          const { url } = await widget.frame({}, ctx);
          return (await request(port, "GET", url, headers)).status;
        });
      assert.equal(await frameStatus(ann), 200);
      assert.equal(await frameStatus(ben), 401);
      assert.equal(await frameStatus(annGone), 401);
      // That request took the groups, and this one gives them back.
      await forbidden(frameStatus(ann));
      assert.equal(await tokenStatus(ann, annPage.token), 200);
    });

    await t.test("a token serves only its own person", async () => {
      assert.equal(await tokenStatus(ben, annPage.token), 401);
      await closed(openSocket(port, ben, annPage.token), WAIT_MS);
    });

    await t.test("a person who keeps another group", async () => {
      const danPage = await open(dan);
      await setKey(danPage, alpha, "dan", 1);
      const later = await open(member("dan", BETA), danPage.token);
      for (const page of [later, danPage]) {
        await forbidden(setKey(page, alpha, "dan", 2));
        await page.run((ctx) => widgetOf(ctx, beta));
      }
    });

    await t.test("revoke-authentik ends each sign-in", async () => {
      // Open a second browser sign-in for ann so revocation proves every
      // active session of the person closes (device links are blocked at proxy).
      const second = await open(ann);

      const pages = [annPage, second];
      const ended = pages.map(({ socket }) => closed(socket, CLOSE_MS));
      const revoke = async (subject) => {
        const args = { subject };
        const answer = await serverCommand(dataRoot, "revoke-authentik", args);
        assert.notEqual(answer.kind, "failed", answer.error);
        return JSON.stringify(answer);
      };
      assert.match(await revoke("ann"), /"revoked":"ann","known":true/);
      await Promise.all(ended);
      for (const { token } of pages) {
        assert.equal(await tokenStatus(ann, token), 401);
        await closed(openSocket(port, ann, token), WAIT_MS);
      }
      await refusedSignIn(annGone);
      // The others stay signed in, and the answer shows a wrong subject.
      assert.equal(await tokenStatus(ben, benPage.token), 200);
      assert.match(await revoke("nobody"), /"known":false/);
    });

    await t.test("the owner ends each sign-in of a person", async () => {
      const page = await open(ann);
      const person = await personOf(page);
      const ended = closed(page.socket, CLOSE_MS);
      await adminPage.run(async (ctx) =>
        (await ctx.get(PeopleSignIns, {})).endSignIns({ person }, ctx),
      );
      await ended;
      assert.equal(await tokenStatus(ann, page.token), 401);
    });

    await t.test("a former administrator is no owner", async () => {
      const eve = edgeHeaders({ user: "eve", groups: ["authentik Admins"] });
      const evePage = await open(eve);
      const eveLeft = member("eve", ALPHA);
      assert.equal(await tokenStatus(eve, evePage.token), 200);
      const eveClosed = closed(evePage.socket, CLOSE_MS);
      assert.equal(await tokenStatus(eveLeft, evePage.token), 401);
      await eveClosed;
      assert.equal(await tokenStatus(eve, evePage.token), 401);
      await closed(openSocket(port, eveLeft, evePage.token), WAIT_MS);
      await refusedSignIn(eveLeft);
    });

    await t.test("promotion revokes the previous member sign-ins", async () => {
      const fay = member("fay", ALPHA);
      const fayPage = await open(fay);
      const faySecond = await open(fay);
      const oldEnded = [fayPage, faySecond].map(({ socket }) =>
        closed(socket, CLOSE_MS),
      );

      const fayAdmin = edgeHeaders({
        user: "fay",
        groups: ["authentik Admins"],
      });
      const promotedToken = await signIn(port, fayAdmin);
      await Promise.all(oldEnded);
      assert.equal(await tokenStatus(fay, fayPage.token), 401);
      assert.equal(await tokenStatus(fay, faySecond.token), 401);
      assert.equal(await tokenStatus(fayAdmin, promotedToken), 200);
    });
  });

  await t.test("invites stay off", async (t) => {
    // Re-open the admin session after owner sign-in revocation above.
    const freshAdmin = await open(ADMIN);
    const { workspace } = alpha;
    const { url } = await freshAdmin.run(async (ctx) =>
      (await placeOf(ctx, alpha)).invite({ role: "viewer" }, ctx),
    );
    const token = new URL(url).hash.slice(1);
    const authorization = `Bearer ${catPage.token}`;
    const ask = (method, path) =>
      request(
        port,
        method,
        path,
        { ...cat, authorization },
        method === "POST" ? { token } : undefined,
      );

    for (const prefix of ["/_pi-roam/invite", "/_p4/invite"]) {
      for (const path of [prefix, `${prefix}/`, `${prefix}/${token}`]) {
        await t.test(path.replace(token, "<token>"), async () => {
          for (const method of ["GET", "POST"]) {
            assert.deepEqual(await ask(method, path), {
              status: 403,
              body: "Invites are disabled on this Pi Roam host.\n",
            });
          }
        });
      }
    }
    await t.test("an encoded path does not pass the proxy", async () => {
      for (const path of ["/_pi-roam/%69nvite/", "/_pi-roam/./invite/"]) {
        assert.equal((await ask("POST", path)).status, 400);
      }
    });
    await t.test("no invite was used", async () => {
      await freshAdmin.run(async (ctx) => {
        const { list } = await ctx.get(InviteLinks, { workspace });
        const links = await rowsOf(list, ctx);
        assert.deepEqual(
          links.map(({ used }) => used),
          [0],
        );
      });
      await catPage.run((ctx) => forbidden(placeOf(ctx, alpha)));
    });
  });
});
