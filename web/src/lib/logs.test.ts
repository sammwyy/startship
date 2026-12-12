import { describe, expect, it } from "vitest";
import {
  createLogParser,
  flatten,
  logMatcher,
  parseLog,
  splitLog,
  toJsonl,
  toText,
} from "./logs";

const parse = (text: string) => parseLog({ text }, 0);

describe("log parsing", () => {
  it("reads level, message and time from JSON fields", () => {
    const line = parse(
      '{"time":"2026-12-10T10:00:01Z","severity":"ERROR","message":"db timeout","retry":3}',
    );
    expect(line.level).toBe("error");
    expect(line.message).toBe("db timeout");
    expect(line.at).toBe(Date.parse("2026-12-10T10:00:01Z"));
    expect(line.fields).toContainEqual(["retry", "3"]);
    expect(parse('{"lvl":"warning","msg":"x"}').level).toBe("warn");
    expect(parse('{"level":30,"msg":"pino"}').level).toBe("info");
    expect(parse('{"level":50,"msg":"pino"}').level).toBe("error");
  });
  it("detects common plain-text severity prefixes", () => {
    expect(parse("[WARN] disk 91% full").level).toBe("warn");
    expect(parse("ERROR: request failed").level).toBe("error");
    expect(parse("2026-12-10 10:00:02 INFO worker ready").level).toBe("info");
    expect(parse('level=debug msg="tick"').level).toBe("debug");
    expect(parse("\u001b[31mERROR\u001b[0m colored").level).toBe("error");
    expect(parse("plain line mentioning error recovery").level).toBeUndefined();
    expect(parse("[1,2]").json).toBeUndefined();
  });
  it("flattens nested JSON fields for the inspector", () => {
    expect(flatten({ http: { status: 500, path: "/a" }, tags: ["x"] })).toEqual(
      [
        ["http.status", "500"],
        ["http.path", "/a"],
        ["tags", '["x"]'],
      ],
    );
  });
  it("splits snapshots without inventing a trailing empty line", () => {
    expect(splitLog("a\nb\n")).toEqual([{ text: "a" }, { text: "b" }]);
    expect(splitLog("")).toEqual([]);
  });
  it("reuses parsed lines across appends and eviction, including duplicates", () => {
    const parse = createLogParser();
    const first = parse(splitLog('discard\n{"msg":"keep"}\nsame\nsame\npar'));
    const second = parse(splitLog('{"msg":"keep"}\nsame\nsame\npartial\nnew'));
    expect(second[0]).toBe(first[1]);
    expect(second[1]).toBe(first[2]);
    expect(second[2]).toBe(first[3]);
    expect(second[3].index).not.toBe(first[4].index);
    expect(second[3].text).toBe("partial");
    const third = parse([{ text: "same", label: "stderr" }]);
    expect(third[0].label).toBe("stderr");
    expect(third[0].index).not.toBe(second[1].index);
  });
});

describe("log search", () => {
  it("matches plain text literally and case-insensitively", () => {
    const { matcher } = logMatcher("a.b", false);
    expect(matcher?.test("XA.BX")).toBe(true);
    expect(matcher?.test("axb")).toBe(false);
    expect(matcher?.ranges("a.b and A.B")).toEqual([
      [0, 3],
      [8, 11],
    ]);
  });
  it("supports regex and reports invalid patterns", () => {
    expect(logMatcher("^err(or)?", true).matcher?.test("Error here")).toBe(
      true,
    );
    expect(logMatcher("(", true).error).toBeTruthy();
    expect(logMatcher("", true).matcher).toBeUndefined();
  });
  it("uses bounded regex syntax and highlighting with UTF-16 offsets", () => {
    expect(logMatcher(String.raw`(.)\1`, true).error).toBeTruthy();
    expect(logMatcher("x".repeat(129), true).error).toContain("128");
    const matcher = logMatcher("a+", true).matcher;
    expect(matcher?.ranges("😀 Aa")).toEqual([[3, 5]]);
    expect(matcher?.ranges("a ".repeat(100))).toHaveLength(64);
  });
  it("exports .log text and .jsonl objects", () => {
    const lines = [
      parse('{"level":"info","msg":"ok"}'),
      parseLog({ text: "[WARN] slow", at: 0, label: "stderr" }, 1),
    ];
    expect(toText(lines)).toBe('{"level":"info","msg":"ok"}\n[WARN] slow');
    expect(
      toJsonl(lines)
        .split("\n")
        .map((l) => JSON.parse(l)),
    ).toEqual([
      { level: "info", msg: "ok" },
      {
        time: "1970-01-01T00:00:00.000Z",
        level: "warn",
        output: "stderr",
        message: "[WARN] slow",
      },
    ]);
  });
});
