// Copied from projects/jomcgi-site/check/browser.mjs, which reads site data
// and so cannot be imported here. README.md says how the two can join.
import { writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import chrome, { inflate } from "@sparticuz/chromium";
import { chromium } from "playwright-core";

/** Starts headless Chromium. The caller closes it. */
export async function launchBrowser() {
  let executablePath = process.env.PAGE_CHECK_BROWSER;
  let env = { ...process.env };
  if (!executablePath) {
    // The npm archive holds chrome-headless-shell, fonts and its shared
    // libraries, so nothing downloads here.
    const require = createRequire(import.meta.url);
    const bin = join(dirname(require.resolve("@sparticuz/chromium")), "../bin");
    await inflate(join(bin, "al2023.tar.br"));
    executablePath = await chrome.executablePath();
    // The bundled fontconfig uses /tmp literally; Bazel sets another TMPDIR.
    const xml = (value) =>
      value.replaceAll("&", "&amp;").replaceAll("<", "&lt;");
    const fontconfig = join(tmpdir(), "page-check-fonts.conf");
    await writeFile(
      fontconfig,
      `<fontconfig><dir>${xml(join(tmpdir(), "fonts"))}</dir><cachedir>${xml(join(tmpdir(), "fonts-cache"))}</cachedir></fontconfig>`,
    );
    env = {
      ...env,
      FONTCONFIG_PATH: join(tmpdir(), "fonts"),
      FONTCONFIG_FILE: fontconfig,
      LD_LIBRARY_PATH: [join(tmpdir(), "al2023/lib"), env.LD_LIBRARY_PATH]
        .filter(Boolean)
        .join(":"),
    };
  }
  // Do not use chrome.args: its serverless defaults disable web security.
  // Playwright's defaults keep the policy and the origin checks on.
  return chromium.launch({
    executablePath,
    env,
    args: [
      "--enable-unsafe-swiftshader",
      // Request routing does not see WebRTC. This stops its UDP packets, also
      // from a frame. The name without "force-" has no effect here.
      "--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
    ],
    headless: true,
    timeout: 30_000,
  });
}
