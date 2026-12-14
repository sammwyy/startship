// @vitest-environment node

import { execFileSync } from "node:child_process";
import {
  cp,
  mkdtemp,
  readFile,
  readdir,
  rm,
  writeFile,
} from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { extname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { withBranding } from "./branding.mjs";

const kit = fileURLToPath(new URL("../../assets/", import.meta.url));
const publicDir = fileURLToPath(new URL("../public/", import.meta.url));
const fixtureMark =
  '<svg xmlns="http://www.w3.org/2000/svg" fill="currentColor"/>';
const fixtureTokens =
  ":root { --startship-lime: #ABCDEF; --startship-ink: #0D1112; --startship-white: #FFFFFF; --startship-lime-on-light: #4D7C0F; }";
let workDir, source, fallback, manifest, logger;

async function snapshot(dir) {
  return Object.fromEntries(
    await Promise.all(
      (await readdir(dir)).map(async (name) => [
        name,
        await readFile(join(dir, name)),
      ]),
    ),
  );
}

beforeEach(async () => {
  workDir = await mkdtemp(join(tmpdir(), "startship-branding-test-"));
  source = join(workDir, "kit");
  fallback = join(workDir, "fallback");
  const paths = [
    "assets/svg/logo-brand.svg",
    "assets/svg/logo-currentcolor.svg",
    "assets/svg/logo-on-light.svg",
    "assets/svg/mark-currentcolor.svg",
    "assets/favicon/favicon.svg",
    "assets/favicon/favicon.ico",
    "assets/favicon/apple-touch-icon.png",
    "assets/favicon/android-chrome-192x192.png",
    "assets/favicon/android-chrome-512x512.png",
    "assets/favicon/maskable-512x512.png",
    "assets/favicon/site.webmanifest",
    "assets/social/og-image.png",
    "assets/tokens.css",
  ];
  manifest = {
    version: "1.2.3",
    tokens: {
      lime: "#ABCDEF",
      ink: "#0D1112",
      white: "#FFFFFF",
      "lime-on-light": "#4D7C0F",
    },
    assets: paths.map((path, index) => {
      const format = extname(path).slice(1);
      return {
        id: `asset-${index}`,
        path,
        format,
        size: ["css", "webmanifest"].includes(format)
          ? null
          : { width: 1, height: 1 },
        colorMode: path.includes("currentcolor") ? "currentColor" : "fixed",
        intendedUse: "Test branding",
      };
    }),
  };
  await cp(kit, join(source, "assets"), { recursive: true });
  await cp(publicDir, fallback, { recursive: true });
  await writeFile(join(source, "manifest.json"), JSON.stringify(manifest));
  await writeFile(
    join(source, "assets/svg/mark-currentcolor.svg"),
    fixtureMark,
  );
  await writeFile(join(source, "assets/tokens.css"), fixtureTokens);
  await writeFile(join(source, "assets/svg/logo-on-light.svg"), fixtureMark);
  await cp(
    join(kit, "social/avatar.png"),
    join(source, "assets/social/og-image.png"),
  );
  logger = { info: vi.fn(), warn: vi.fn() };
});

afterEach(async () => {
  await rm(workDir, { recursive: true, force: true });
});

async function sync(env) {
  const bundled = await snapshot(fallback);
  const output = await withBranding(snapshot, { env, fallback, logger });
  expect(await snapshot(fallback)).toEqual(bundled);
  return { output, bundled };
}

it("uses the complete local kit and leaves the bundled files as-is", async () => {
  const { output } = await sync({ STARTSHIP_BRANDING_DIR: source });
  expect(output["mark-currentcolor.svg"].toString()).toBe(fixtureMark);
  expect(output["tokens.css"].toString()).toBe(fixtureTokens);
  expect(output["logo-on-light.svg"].toString()).toBe(fixtureMark);
  expect(output["og-image.png"]).toEqual(
    await readFile(join(source, "assets/social/og-image.png")),
  );
  expect(logger.info).toHaveBeenCalledWith(
    expect.stringContaining("synced 1.2.3"),
  );
  expect(logger.warn).not.toHaveBeenCalled();
});

it("downloads the kit from an alternate tarball URL", async () => {
  const archive = execFileSync("tar", ["-czf", "-", "-C", workDir, "kit"]);
  const server = createServer((_request, response) => response.end(archive));
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  try {
    const { output } = await sync({
      STARTSHIP_BRANDING_TARBALL_URL: `http://127.0.0.1:${server.address().port}`,
    });
    expect(output["mark-currentcolor.svg"].toString()).toBe(fixtureMark);
    expect(logger.warn).not.toHaveBeenCalled();
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
});

it("uses the bundled fallback in explicit offline mode", async () => {
  const { output, bundled } = await sync({
    STARTSHIP_BRANDING_OFFLINE: "1",
    STARTSHIP_BRANDING_DIR: source,
  });
  expect(output).toEqual(bundled);
  expect(logger.info).toHaveBeenCalledWith(expect.stringContaining("offline"));
});

it("uses the bundled fallback when the URL is unreachable", async () => {
  const { output, bundled } = await sync({
    STARTSHIP_BRANDING_TARBALL_URL: "http://127.0.0.1:1",
  });
  expect(output).toEqual(bundled);
  expect(logger.warn).toHaveBeenCalledWith(expect.stringContaining("fallback"));
});

it("uses the bundled fallback when manifest metadata is invalid", async () => {
  delete manifest.assets.at(-1).size;
  await writeFile(join(source, "manifest.json"), JSON.stringify(manifest));
  const { output, bundled } = await sync({ STARTSHIP_BRANDING_DIR: source });
  expect(output).toEqual(bundled);
  expect(logger.warn).toHaveBeenCalledWith(
    expect.stringContaining("Invalid asset entry"),
  );
});

it("uses the bundled fallback when a required file is missing", async () => {
  await rm(join(source, "assets/tokens.css"));
  const { output, bundled } = await sync({ STARTSHIP_BRANDING_DIR: source });
  expect(output).toEqual(bundled);
  expect(logger.warn).toHaveBeenCalledWith(
    expect.stringContaining("tokens.css"),
  );
});

it("uses the bundled fallback when a required image is invalid", async () => {
  await writeFile(
    join(source, "assets/favicon/apple-touch-icon.png"),
    "not a PNG",
  );
  const { output, bundled } = await sync({ STARTSHIP_BRANDING_DIR: source });
  expect(output).toEqual(bundled);
  expect(logger.warn).toHaveBeenCalledWith(
    expect.stringContaining("Invalid branding asset"),
  );
});
