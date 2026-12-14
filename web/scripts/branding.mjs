import { execFileSync } from "node:child_process";
import { cp, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, extname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { gunzipSync } from "node:zlib";

const mainTarball =
  "https://codeload.github.com/sammwyy/startship-branding/tar.gz/refs/heads/main";
const bundledPublic = fileURLToPath(new URL("../public/", import.meta.url));
const required = [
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
const tokenNames = ["lime", "ink", "white", "lime-on-light"];
const id = /^[a-z0-9]+(-[a-z0-9]+)*$/;
const hex = /^#[0-9a-f]{6}$/i;
const assetPath =
  /^assets\/([a-z0-9]+(-[a-z0-9]+)*\/)*[a-z0-9]+(-[a-z0-9]+)*\.[a-z]+$/;
const formats = ["svg", "png", "jpg", "webp", "ico", "css", "webmanifest"];
const record = (value) =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const dimension = (value) => Number.isInteger(value) && value > 0;

function validateManifest(manifest) {
  if (
    !record(manifest) ||
    typeof manifest.version !== "string" ||
    !/^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(manifest.version) ||
    !record(manifest.tokens) ||
    !tokenNames.every((name) => typeof manifest.tokens[name] === "string") ||
    !Object.entries(manifest.tokens).every(
      ([name, color]) =>
        id.test(name) && typeof color === "string" && hex.test(color),
    ) ||
    !Array.isArray(manifest.assets)
  ) {
    throw new Error("Invalid branding manifest");
  }
  const paths = new Set();
  const ids = new Set();
  for (const asset of manifest.assets) {
    if (
      !record(asset) ||
      typeof asset.id !== "string" ||
      !id.test(asset.id) ||
      ids.has(asset.id) ||
      typeof asset.path !== "string" ||
      !assetPath.test(asset.path) ||
      paths.has(asset.path) ||
      !formats.includes(asset.format) ||
      extname(asset.path) !== "." + asset.format ||
      (["css", "webmanifest"].includes(asset.format)
        ? asset.size !== null
        : !record(asset.size) ||
          !dimension(asset.size.width) ||
          !dimension(asset.size.height)) ||
      (asset.colorMode !== "fixed" &&
        !(asset.colorMode === "currentColor" && asset.format === "svg")) ||
      typeof asset.intendedUse !== "string" ||
      !asset.intendedUse.trim()
    ) {
      throw new Error("Invalid asset entry in branding manifest");
    }
    ids.add(asset.id);
    paths.add(asset.path);
  }
  for (const path of required) {
    if (!paths.has(path)) throw new Error(`Missing from manifest: ${path}`);
  }
}

function validateAsset(path, content, tokens) {
  const format = extname(path);
  let valid;
  switch (format) {
    case ".svg":
      valid = /^\s*(?:<\?xml[^>]*\?>\s*)?<svg\b[\s\S]*(?:<\/svg>|\/>)\s*$/.test(
        content.toString(),
      );
      break;
    case ".png":
      valid =
        content.length >= 33 &&
        content.subarray(0, 8).toString("hex") === "89504e470d0a1a0a" &&
        content.toString("ascii", 12, 16) === "IHDR";
      break;
    case ".ico":
      valid =
        content.length >= 22 &&
        content.readUInt32LE(0) === 0x00010000 &&
        content.readUInt16LE(4) > 0;
      break;
    case ".css": {
      const css = content.toString();
      valid = tokenNames.every((name) =>
        new RegExp(`--startship-${name}:\\s*${tokens[name]}\\s*[;}]`, "i").test(
          css,
        ),
      );
      break;
    }
    case ".webmanifest": {
      const manifest = JSON.parse(content.toString());
      valid =
        Array.isArray(manifest?.icons) &&
        required
          .filter((path) => /\/(android-chrome-|maskable-)/.test(path))
          .every((path) =>
            manifest.icons.some(
              ({ src }) =>
                src === basename(path) || src === "/" + basename(path),
            ),
          );
      break;
    }
  }
  if (!valid) throw new Error(`Invalid branding asset: ${path}`);
}

async function tarballSource(url, workDir) {
  const response = await fetch(url, { signal: AbortSignal.timeout(15_000) });
  if (!response.ok)
    throw new Error(`Branding download returned HTTP ${response.status}`);
  const archive = join(workDir, "branding.tar");
  const tar = gunzipSync(Buffer.from(await response.arrayBuffer()), {
    maxOutputLength: 32 * 1024 * 1024,
  });
  await writeFile(archive, tar);
  const entries = execFileSync("tar", ["-tf", archive], { encoding: "utf8" })
    .trim()
    .split("\n");
  const manifests = entries.filter((path) =>
    /^[\w.-]+\/manifest\.json$/.test(path),
  );
  if (manifests.length !== 1)
    throw new Error("Expected one root manifest in branding archive");
  const prefix = manifests[0].slice(0, -"manifest.json".length);
  const revision =
    tar[156] === 103
      ? tar
          .subarray(512, 1024)
          .toString()
          .match(/\bcomment=([a-f0-9]{40})\n/)?.[1]
      : undefined;
  return {
    label: revision ?? url,
    read(path) {
      const member = prefix + path;
      if (entries.filter((entry) => entry === member).length !== 1) {
        throw new Error(`Expected one archive entry for ${path}`);
      }
      return execFileSync("tar", ["-xOf", archive, member], {
        maxBuffer: 8 * 1024 * 1024,
      });
    },
  };
}

export async function withBranding(
  build,
  { env = process.env, fallback = bundledPublic, logger = console } = {},
) {
  if (env.STARTSHIP_BRANDING_OFFLINE === "1") {
    logger.info("Startship branding: offline; using bundled fallback");
    return build(fallback);
  }

  let workDir;
  let publicDir = fallback;
  try {
    workDir = await mkdtemp(join(tmpdir(), "startship-branding-"));
    const override = env.STARTSHIP_BRANDING_DIR;
    const source = override
      ? {
          label: resolve(override),
          read: (path) => readFile(join(override, path)),
        }
      : await tarballSource(
          env.STARTSHIP_BRANDING_TARBALL_URL || mainTarball,
          workDir,
        );
    const manifest = JSON.parse(
      (await source.read("manifest.json")).toString(),
    );
    validateManifest(manifest);
    const assets = await Promise.all(
      required.map(async (path) => {
        const content = await source.read(path);
        validateAsset(path, content, manifest.tokens);
        return [basename(path), content];
      }),
    );
    const staging = join(workDir, "public");
    await cp(fallback, staging, { recursive: true });
    await Promise.all(
      assets.map(([name, content]) => writeFile(join(staging, name), content)),
    );
    logger.info(
      `Startship branding: synced ${manifest.version} from ${source.label}`,
    );
    publicDir = staging;
  } catch (error) {
    logger.warn(
      `Startship branding: using bundled fallback (${error.message})`,
    );
  }

  try {
    return await build(publicDir);
  } finally {
    if (workDir) await rm(workDir, { recursive: true, force: true });
  }
}
