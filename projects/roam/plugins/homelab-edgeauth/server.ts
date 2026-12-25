import { createHash, timingSafeEqual } from "node:crypto";
import {
  type Context,
  contribute,
  defineFacet,
  SIGN_IN_STORAGE,
  type Ctx,
  type PersonId,
  TOKEN_PROTOCOL,
} from "@earendil-works/pi-roam/v1";
import {
  Authenticators,
  Http,
  type HttpRequest,
  type HttpResponse,
  LinkOpened,
  PageHeadScripts,
  People,
  PublicAddresses,
  ServerCommands,
} from "@earendil-works/pi-roam/v1/server";
import {
  SignInFlow,
  SignInProviders,
  SignIns,
} from "@earendil-works/pi-roam/v1/server/sign-in";
import { messages } from "./messages.ts";
import { edgeAuthPlugin } from "./plugin.ts";

const PROVIDER = "authentik";
const SIGN_IN_PATH = `/_pi-roam/sign-in/${PROVIDER}/`;
// The source under which the sign-in plugin of the pinned host stores the groups
// of this provider (its `flow.ts`). `setSourceGroups` replaces only these.
const GROUP_SOURCE = {
  kind: "plugin",
  plugin: "pi.sign-in",
  name: PROVIDER,
} as const;
const URL_TOKEN_PARAM = "pi-roam-token";
const NO_STORE = { "Cache-Control": "no-store" } as const;
const HOST_PATTERN =
  /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$/;

const STYLE =
  ":root{color-scheme:light dark;background:oklch(99.14% 0 0);color:oklch(17.76% 0 0);font:400 1rem/1.5rem system-ui,sans-serif}" +
  "@media (prefers-color-scheme:dark){:root{background:oklch(22.27% 0 0);color:oklch(97.31% 0 0)}}" +
  "body{box-sizing:border-box;display:grid;place-items:center;min-height:100vh;min-height:100dvh;margin:0;padding:1.5rem}" +
  "#status{max-width:28rem;margin:0;text-align:center}";

const PAGE_CSP = {
  "style-src": [
    `'sha256-${createHash("sha256").update(STYLE).digest("base64")}'`,
  ],
} as const;

function parseList(raw: string | undefined): string[] {
  if (!raw) return [];
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter((s) => s.length > 0);
}

function secretMatches(given: string | null, expected: string): boolean {
  if (!given || expected.length === 0) return false;
  const a = Buffer.from(given, "utf8");
  const b = Buffer.from(expected, "utf8");
  return a.length === b.length && timingSafeEqual(a, b);
}

function browserLabel(ua: string | null): string {
  if (!ua) return "Browser";
  return ua.slice(0, 80);
}

// The token of a request, read as the sign-in plugin of the host reads it.
function requestToken(request: HttpRequest): string | undefined {
  const bearer = /^Bearer\s+(\S+)$/i.exec(
    request.headers.get("authorization") ?? "",
  )?.[1];
  if (bearer !== undefined) return bearer;
  return (request.headers.get("sec-websocket-protocol") ?? "")
    .split(",")
    .map((protocol) => protocol.trim())
    .find((protocol) => protocol.startsWith(TOKEN_PROTOCOL))
    ?.slice(TOKEN_PROTOCOL.length);
}

type VerifiedCaller = {
  readonly subject: string;
  readonly name: string;
  readonly groups: readonly string[];
  readonly isAdmin: boolean;
  readonly allowed: boolean;
};

function readVerifiedCaller(
  request: HttpRequest,
  proxySecret: string,
  adminGroups: ReadonlySet<string>,
  allowedGroups: ReadonlySet<string>,
): VerifiedCaller | undefined {
  if (!secretMatches(request.headers.get("x-roam-proxy-secret"), proxySecret))
    return undefined;
  const subject = request.headers.get("x-roam-user")?.trim();
  if (!subject) return undefined;
  const name = (request.headers.get("x-roam-name")?.trim() || subject).slice(
    0,
    200,
  );
  const groups = parseList(request.headers.get("x-roam-groups") ?? undefined);
  const isAdmin = groups.some((g) => adminGroups.has(g));
  const allowed = isAdmin || groups.some((g) => allowedGroups.has(g));
  return { subject, name, groups, isAdmin, allowed };
}

function signInPage(nonce: string): string {
  return [
    "<!doctype html>",
    '<html lang="en">',
    '<meta charset="utf-8">',
    '<meta name="viewport" content="width=device-width, initial-scale=1">',
    '<meta name="color-scheme" content="light dark">',
    "<title>Pi Roam · Authentik</title>",
    `<style>${STYLE}</style>`,
    "<p id=status>Signing in with Authentik…</p>",
    `<script nonce="${nonce}">`,
    "const status = document.getElementById('status');",
    `fetch(${JSON.stringify(SIGN_IN_PATH)}, { method: 'POST' })`,
    "  .then((r) => (r.ok || r.status === 403 ? r.json().catch(() => undefined) : undefined), () => undefined)",
    "  .then((answer) => {",
    `    if (typeof answer?.token === 'string') { localStorage.setItem(${JSON.stringify(SIGN_IN_STORAGE)}, answer.token);`,
    "      const route = new URLSearchParams(location.hash.slice(1)).get('route');",
    "      if (route?.startsWith('/') && route.length <= 2048 && !route.startsWith('//') && !route.startsWith('/_')) {",
    "        const url = new URL(location.origin + route);",
    "        if (url.pathname + url.search === route) { location.replace(url.href); return; }",
    "      }",
    "      location.replace(answer.open || '/'); return; }",
    "    status.textContent = answer?.refused === 'no-access' ? 'Access denied for your Authentik groups.' : 'Sign-in failed. Reload to try again.';",
    "  });",
    "</script>",
  ].join("\n");
}

function signedOutRedirectScript(publicHost: string): string {
  return [
    "(() => {",
    `  if (location.host.toLowerCase() !== ${JSON.stringify(publicHost)}) return;`,
    "  if (location.pathname.startsWith('/_pi-roam/') || location.pathname.startsWith('/_p4/')) return;",
    "  const route = location.pathname + location.search;",
    `  location.replace(${JSON.stringify(SIGN_IN_PATH)} + '#route=' + encodeURIComponent(route));`,
    "})();",
  ].join("\n");
}

export default defineFacet((host) => {
  const rawHost = process.env.PI_ROAM_PUBLIC_HOST?.trim().toLowerCase() ?? "";
  const publicHost = HOST_PATTERN.test(rawHost) ? rawHost : "";
  const proxySecret = process.env.PI_ROAM_PROXY_NONCE ?? "";
  const adminGroups = new Set(
    parseList(process.env.PI_ROAM_ADMIN_GROUPS ?? "authentik Admins"),
  );
  const allowedGroups = new Set(parseList(process.env.PI_ROAM_ALLOWED_GROUPS));

  contribute(host, edgeAuthPlugin.id("edge-auth"), (self) => {
    const flowRef = self.get(SignInFlow, {});
    const peopleRef = self.get(People, {});
    const signInsRef = self.get(SignIns, {});

    // Serializes identity changes, sign-ins, and revocations for one subject so
    // concurrent admin and member requests cannot interleave a remap.
    const subjectLocks = new Map<string, Promise<unknown>>();
    const withSubjectLock = async <T>(
      subject: string,
      work: () => Promise<T>,
    ): Promise<T> => {
      const prior = subjectLocks.get(subject) ?? Promise.resolve();
      const next = prior.catch(() => undefined).then(work);
      subjectLocks.set(subject, next);
      try {
        return await next;
      } finally {
        if (subjectLocks.get(subject) === next) subjectLocks.delete(subject);
      }
    };

    // The person whom the host knows for a caller. An administrator is the owner
    // of the host. A person who lost the admin group keeps that identity in the
    // host, so without the group it names nobody.
    const personOf = async (
      caller: VerifiedCaller,
      context: Context,
    ): Promise<{
      person: PersonId | null;
      owner: PersonId;
      wasAdmin: boolean;
    }> => {
      const owner = (await peopleRef.owner({}, context)).person;
      if (caller.isAdmin) return { person: owner, owner, wasAdmin: false };
      const person = await flowRef.personOf(
        { provider: PROVIDER, subject: caller.subject },
        context,
      );
      if (person === owner) return { person: null, owner, wasAdmin: true };
      return { person, owner, wasAdmin: false };
    };

    // The requests that may act, each with the person whom the edge names. A
    // request that is not here is refused, also after an error in the check.
    const admitted = new WeakMap<HttpRequest, PersonId>();

    // The host waits for this before it opens a connection or runs a route. It
    // signs nobody in: that stays with the sign-in plugin, which comes after it.
    self.contribute(Authenticators, async (request, context) => {
      if (request.provenance.kind !== "remote") return undefined;
      const token = requestToken(request);
      if (token === undefined && !request.query.has(URL_TOKEN_PARAM))
        return undefined;
      const caller = readVerifiedCaller(
        request,
        proxySecret,
        adminGroups,
        allowedGroups,
      );
      if (!caller) return undefined;
      const { person, owner, wasAdmin } = await personOf(caller, context);
      if (wasAdmin) {
        // Only revoke owner sign-ins when a demoted administrator presents a
        // live owner token (or no header token, i.e., a URL frame token). An
        // already-revoked pre-promotion member token must not sign out owners.
        if (token === undefined) {
          await signInsRef.revokeOf({ persons: [owner] }, context);
        } else {
          const principal = await signInsRef.verify(token, context);
          if (principal?.kind === "person" && principal.person === owner) {
            await signInsRef.revokeOf({ persons: [owner] }, context);
          }
        }
        return undefined;
      }
      if (person === null) return undefined;
      if (token !== undefined) {
        const principal = await signInsRef.verify(token, context);
        if (principal?.kind !== "person" || principal.person !== person)
          return undefined;
      }
      // The groups of the edge replace the old ones for each open connection of
      // the person. The owner has every right without a group.
      if (!caller.isAdmin) {
        await peopleRef.setSourceGroups(
          { source: GROUP_SOURCE, person, groups: [...caller.groups] },
          context,
        );
      }
      if (caller.allowed) admitted.set(request, person);
      return undefined;
    });

    self.contribute(Http, {
      ...(publicHost ? { hosts: [publicHost] } : {}),
      csp: PAGE_CSP,
      wraps: [
        {
          name: "edge-person",
          phase: "observe",
          scope: "all",
          wrap: async (request, next, ctx) => {
            const { principal } = ctx;
            if (
              request.provenance.kind === "remote" &&
              principal !== undefined &&
              (principal.kind !== "person" ||
                principal.person !== admitted.get(request))
            ) {
              // The page forgets its token on a 401 and signs in again.
              return { kind: "error", status: 401 };
            }
            return next(request);
          },
        },
      ],
    });
    if (publicHost) {
      self.contribute(PublicAddresses, {
        kind: "host",
        origin: `https://${publicHost}`,
      });
      self.contribute(PageHeadScripts, {
        when: "signedOut",
        source: signedOutRedirectScript(publicHost),
      });
    }

    self.contribute(SignInProviders, {
      name: PROVIDER,
      title: messages.message("providerTitle"),
      routes: {
        "GET /": async (request): Promise<HttpResponse> => {
          const caller = readVerifiedCaller(
            request,
            proxySecret,
            adminGroups,
            allowedGroups,
          );
          if (!caller || !caller.allowed) return { kind: "error", status: 403 };
          return {
            kind: "html",
            body: signInPage(request.nonce),
            headers: NO_STORE,
          };
        },
        "POST /": async (request, ctx: Ctx): Promise<HttpResponse> => {
          const caller = readVerifiedCaller(
            request,
            proxySecret,
            adminGroups,
            allowedGroups,
          );
          if (!caller) return { kind: "error", status: 403 };
          return withSubjectLock(caller.subject, async () => {
            const flow = await ctx.get(SignInFlow, {});
            const { person: owner, name: ownerName } = await (
              await ctx.get(People, {})
            ).owner({}, ctx);
            const existing = await flow.personOf(
              { provider: PROVIDER, subject: caller.subject },
              ctx,
            );
            // The identity of a former administrator is still the owner; revoke
            // owner sign-ins so an already-open admin socket closes immediately.
            const wasAdmin = !caller.isAdmin && existing === owner;
            if (wasAdmin) {
              await signInsRef.revokeOf({ persons: [owner] }, ctx);
            }
            if (!caller.allowed || wasAdmin) {
              return {
                kind: "json",
                status: 403,
                value: { refused: "no-access" },
                headers: NO_STORE,
              };
            }
            if (caller.isAdmin) {
              // Revoke the previous member person's sign-ins (including device
              // links) before remapping the subject to the owner.
              if (existing !== null && existing !== owner) {
                await signInsRef.revokeOf({ persons: [existing] }, ctx);
              }
              await flow.identify(
                {
                  provider: PROVIDER,
                  subject: caller.subject,
                  person: owner,
                },
                ctx,
              );
              const done = await flow.complete(
                {
                  provider: PROVIDER,
                  subject: caller.subject,
                  name: ownerName,
                  makes: "none",
                  groups: [...caller.groups],
                  label: browserLabel(request.headers.get("user-agent")),
                  kind: "browser",
                },
                ctx,
              );
              if (done.kind !== "signed-in")
                return { kind: "error", status: 403 };
              return {
                kind: "json",
                value: { token: done.issued.token, open: "/" },
                headers: NO_STORE,
              };
            }
            const done = await flow.complete(
              {
                provider: PROVIDER,
                subject: caller.subject,
                name: caller.name,
                makes: "person",
                groups: [...caller.groups],
                label: browserLabel(request.headers.get("user-agent")),
                kind: "browser",
              },
              ctx,
            );
            if (done.kind !== "signed-in")
              return { kind: "error", status: 403 };
            const verified = await signInsRef.verify(done.issued.token, ctx);
            if (verified?.kind !== "person" || verified.person === owner) {
              return { kind: "error", status: 403 };
            }
            return {
              kind: "json",
              value: { token: done.issued.token, open: "/" },
              headers: NO_STORE,
            };
          });
        },
      },
    });

    self.contribute(LinkOpened, (request, close) => {
      if (!publicHost || request.provenance.kind !== "remote") return undefined;
      if (!admitted.has(request)) close();
      return undefined;
    });

    self.contribute(ServerCommands, {
      name: "revoke-authentik",
      run: async (context, args) => {
        const subject =
          typeof args === "object" && args !== null && "subject" in args
            ? args.subject
            : undefined;
        if (typeof subject !== "string" || subject.trim() === "") {
          throw new Error("revoke-authentik: subject string is required");
        }
        const identity = { provider: PROVIDER, subject: subject.trim() };
        return withSubjectLock(identity.subject, async () => {
          const person = await flowRef.personOf(identity, context);
          await flowRef.revokeIdentity(identity, context);
          // A device link signs in with the provider `link`, so only the person
          // names all sign-ins. Administrators share one person, the owner: the
          // command signs all of them out, and the others sign in again.
          if (person !== null) {
            await signInsRef.revokeOf({ persons: [person] }, context);
          }
          return { revoked: identity.subject, known: person !== null };
        });
      },
    });
  });
});
