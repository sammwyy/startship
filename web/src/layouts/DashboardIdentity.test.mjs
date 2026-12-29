import { readFileSync } from "node:fs";
import { afterEach, beforeEach, expect, it } from "vitest";
import { accents } from "../lib/theme";

const identityCSS = readFileSync("src/layouts/DashboardIdentity.css", "utf8");
const baseCSS = readFileSync("style.css", "utf8");
const dashboardCSS = readFileSync("src/styles.css", "utf8");
const historyCSS = readFileSync(
  "src/components/ObservabilityHistory.css",
  "utf8",
);
const root = document.documentElement;
let stylesheet;

beforeEach(() => {
  stylesheet = document.createElement("style");
  stylesheet.textContent = identityCSS;
  document.head.append(stylesheet);
  root.dataset.dashboardContext = "workspace";
});

afterEach(() => {
  stylesheet.remove();
  delete root.dataset.dashboardContext;
  delete root.dataset.theme;
  delete root.dataset.themeStyle;
  delete root.dataset.accent;
});

const surfaces = [
  ...["workspace", "project", "system"].flatMap((context) =>
    ["backdrop", "capsule"].map((layer) => `--${context}-${layer}`),
  ),
  "--identity-selected",
  "--identity-selected-text",
  "--raised",
  "--field",
  "--line",
  "--line-strong",
  "--muted",
  "--faint",
];
const cards = ["--identity-card", "--identity-inset"];

it("spaces settings panels and checkbox options, and gives field triggers native field padding and radius", () => {
  stylesheet.textContent = baseCSS + dashboardCSS + identityCSS + historyCSS;

  const stack = document.createElement("div");
  stack.className = "sidebar-layout settings-stack";
  const options = document.createElement("div");
  options.className = "check-options";
  const input = document.createElement("input");
  const trigger = document.createElement("button");
  trigger.className = "field-trigger";
  const heading = document.createElement("header");
  heading.className = "section-head";
  const history = document.createElement("section");
  history.className = "observability-history";
  stack.append(heading, options, input, trigger, history);
  document.body.append(stack);

  try {
    expect(getComputedStyle(stack).display).toBe("grid");
    expect(getComputedStyle(stack).gap).toBe("16px");
    expect(getComputedStyle(heading).marginBottom).toBe("0px");
    expect(Number.parseFloat(getComputedStyle(history).marginBlock)).toBe(0);
    expect(getComputedStyle(options).display).toBe("grid");
    expect(getComputedStyle(options).gap).toBe("8px");
    expect(getComputedStyle(trigger).padding).toBe("10px 12px");
    expect(getComputedStyle(trigger).padding).toBe(
      getComputedStyle(input).padding,
    );
    expect(getComputedStyle(trigger).borderRadius).toBe("12px");
    expect(getComputedStyle(trigger).borderRadius).toBe(
      getComputedStyle(input).borderRadius,
    );
  } finally {
    stack.remove();
  }
});

it.each(["dark", "light"])(
  "uses neutral %s surfaces in carbon and accent mixes by default",
  (theme) => {
    root.dataset.theme = theme;
    root.dataset.accent = "pink";
    root.dataset.themeStyle = "carbon";
    const themedSurfaces = [
      ...surfaces,
      ...(theme === "light" ? ["--text"] : cards),
    ];
    const carbon = getComputedStyle(root);
    delete root.dataset.themeStyle;
    const tinted = getComputedStyle(root);

    for (const token of themedSurfaces) {
      const neutral = carbon
        .getPropertyValue(token)
        .match(/^var\((--[^)]+)\)$/)?.[1];
      expect(neutral, token).toBeDefined();
      expect(carbon.getPropertyValue(neutral), neutral).toMatch(
        /^#([\da-f])\1{2}$|^#([\da-f]{2})\2{2}([\da-f]{2})?$/i,
      );
      const value = tinted.getPropertyValue(token);
      expect(value, token).toContain(`var(${neutral})`);
      expect(value, token).toMatch(/var\(--(?:surface|text)-tint\)/);
    }
    for (const palette of [carbon, tinted]) {
      expect(palette.getPropertyValue("--dashboard-field-line")).toBe(
        "var(--line-strong)",
      );
      if (theme === "light") {
        for (const token of cards) {
          expect(palette.getPropertyValue(token), token).toBe("#fff");
        }
      }
    }

    delete root.dataset.dashboardContext;
    expect(getComputedStyle(root).getPropertyValue("--identity-card")).toBe("");
  },
);

it.each([
  ["dark", "#453a26", "#f5dba6", "#383348", "#dfd4fa", "", ""],
  ["light", "#fff0cf", "#70501b", "#ece5fb", "#625080", "#40621c", "#e6f5ce"],
])(
  "keeps %s status colors distinct from accent decorations",
  (
    theme,
    attention,
    attentionText,
    resting,
    restingText,
    success,
    successBg,
  ) => {
    root.dataset.theme = theme;
    const sidebar = document.createElement("div");
    sidebar.className = "sidebar-layout";
    const top = document.createElement("div");
    top.className = "sidebar-top";
    sidebar.append(top);
    document.body.append(sidebar);
    try {
      for (const style of ["carbon", "tinted"]) {
        root.dataset.themeStyle = style;
        for (const accent of accents) {
          root.dataset.accent = accent;
          const palette = getComputedStyle(root);
          for (const token of ["--identity-primary-tint", "--identity-mint"]) {
            expect(palette.getPropertyValue(token), token).toMatch(
              /^color-mix\(in srgb,\s*var\(--accent\)/,
            );
          }
          for (const token of [
            "--identity-primary-label",
            "--identity-mint-text",
          ]) {
            expect(palette.getPropertyValue(token), token).toBe(
              "var(--accent-ink)",
            );
          }
          for (const [token, expected] of Object.entries({
            "--identity-attention": attention,
            "--identity-attention-text": attentionText,
            "--identity-resting": resting,
            "--identity-resting-text": restingText,
            "--success": success,
            "--success-bg": successBg,
            "--error": "",
            "--error-bg": "",
            "--warning": "",
            "--warning-bg": "",
          })) {
            expect(palette.getPropertyValue(token), token).toBe(expected);
          }
          if (theme === "light") {
            expect(
              getComputedStyle(top).getPropertyValue(
                "--dashboard-brand-accent",
              ),
            ).toBe(
              accent === "green"
                ? "var(--startship-lime-on-light, #4d7c0f)"
                : "var(--accent-ink)",
            );
          }
        }
      }
    } finally {
      sidebar.remove();
    }
  },
);
