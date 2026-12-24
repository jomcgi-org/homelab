import { createHash, timingSafeEqual } from "node:crypto";
import {
  BACKGROUND_CONTEXT,
  contribute,
  defineFacet,
  SIGN_IN_STORAGE,
  type Ctx,
  type PiRoamPrincipal,
} from "@earendil-works/pi-roam/v1";
import {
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
} from "@earendil-works/pi-roam/v1/server/sign-in";
import { messages } from "./messages.ts";
import { edgeAuthPlugin } from "./plugin.ts";

const PROVIDER = "authentik";
const SIGN_IN_PATH = `/_pi-roam/sign-in/${PROVIDER}/`;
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

    self.contribute(Http, {
      ...(publicHost ? { hosts: [publicHost] } : {}),
      csp: PAGE_CSP,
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
          if (!caller.allowed) {
            return {
              kind: "json",
              status: 403,
              value: { refused: "no-access" },
              headers: NO_STORE,
            };
          }
          const flow = await ctx.get(SignInFlow, {});
          if (caller.isAdmin) {
            const owner = await (await ctx.get(People, {})).owner({}, ctx);
            await flow.identify(
              {
                provider: PROVIDER,
                subject: caller.subject,
                person: owner.person,
              },
              ctx,
            );
            const done = await flow.complete(
              {
                provider: PROVIDER,
                subject: caller.subject,
                name: owner.name,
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
          if (done.kind !== "signed-in") return { kind: "error", status: 403 };
          return {
            kind: "json",
            value: { token: done.issued.token, open: "/" },
            headers: NO_STORE,
          };
        },
      },
    });

    self.contribute(LinkOpened, (request, close) => {
      if (!publicHost || request.provenance.kind !== "remote") return undefined;
      const caller = readVerifiedCaller(
        request,
        proxySecret,
        adminGroups,
        allowedGroups,
      );
      if (!caller || !caller.allowed) {
        close();
        return undefined;
      }
      const principal = (request as { principal?: PiRoamPrincipal }).principal;
      if (principal?.kind === "person") {
        let closed = false;
        const verify = async () => {
          try {
            const expectedPerson = caller.isAdmin
              ? (await peopleRef.owner({}, BACKGROUND_CONTEXT)).person
              : await flowRef.personOf(
                  { provider: PROVIDER, subject: caller.subject },
                  BACKGROUND_CONTEXT,
                );
            if (!closed && expectedPerson !== principal.person) {
              close();
            }
          } catch {
            if (!closed) close();
          }
        };
        void verify();
        return () => {
          closed = true;
        };
      }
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
        const flow = await self.get(SignInFlow, {});
        await flow.revokeIdentity(
          { provider: PROVIDER, subject: subject.trim() },
          context,
        );
        return { revoked: subject.trim() };
      },
    });
  });
});
