import { RE2JS } from "re2js";

export type LogLevel = "error" | "warn" | "info" | "debug";
export const logLevels: LogLevel[] = ["error", "warn", "info", "debug"];

export interface LogSource {
  text: string;
  at?: number;
  label?: string;
}

export interface LogLine {
  index: number;
  raw: string;
  text: string;
  at?: number;
  label?: string;
  level?: LogLevel;
  message: string;
  json?: Record<string, unknown>;
  fields: [string, string][];
  details?: [string, string][];
}

const ansi = /\x1b\[[0-9;?]*[A-Za-z]/g;
const levelKeys = ["level", "severity", "lvl", "log.level", "loglevel"];
const messageKeys = ["msg", "message", "event", "error", "err"];
const timeKeys = ["time", "timestamp", "ts", "@timestamp", "t", "datetime"];
const words: Record<string, LogLevel> = {
  error: "error",
  err: "error",
  fatal: "error",
  critical: "error",
  crit: "error",
  panic: "error",
  alert: "error",
  emerg: "error",
  emergency: "error",
  severe: "error",
  warn: "warn",
  warning: "warn",
  info: "info",
  information: "info",
  notice: "info",
  debug: "debug",
  trace: "debug",
  verbose: "debug",
};

export function normalizeLevel(value: unknown): LogLevel | undefined {
  if (typeof value === "number") {
    // Pino/Bunyan numeric levels.
    if (value >= 50) return "error";
    if (value >= 40) return "warn";
    if (value >= 30) return "info";
    return "debug";
  }
  if (typeof value !== "string") return undefined;
  return words[value.trim().toLowerCase()];
}

export function plainLevel(text: string): LogLevel | undefined {
  const logfmt = /(?:^|\s)(?:level|lvl|severity)=["']?([A-Za-z]+)/.exec(text);
  if (logfmt) return normalizeLevel(logfmt[1]);
  for (const token of text.trimStart().split(/\s+/, 4)) {
    const bracketed = /^[[(<]/.test(token);
    const [head, ...rest] = token.split(":");
    const word = head.replace(/^[[(<|]+|[\])>|!.,-]+$/g, "");
    const level = words[word.toLowerCase()];
    if (!level) continue;
    if (bracketed || rest.length > 0 || word === word.toUpperCase())
      return level;
  }
  return undefined;
}

function parseTime(value: unknown): number | undefined {
  if (typeof value === "number" && Number.isFinite(value)) {
    if (value > 1e14) return value / 1e6;
    if (value > 1e11) return value;
    if (value > 1e8) return value * 1000;
    return undefined;
  }
  if (typeof value === "string") {
    if (/^\d+(\.\d+)?$/.test(value)) return parseTime(Number(value));
    const at = Date.parse(value);
    return Number.isNaN(at) ? undefined : at;
  }
  return undefined;
}

function display(value: unknown) {
  return typeof value === "string" ? value : JSON.stringify(value);
}

export function flatten(
  value: Record<string, unknown>,
  prefix = "",
  out: [string, string][] = [],
) {
  for (const [key, item] of Object.entries(value)) {
    const path = prefix ? `${prefix}.${key}` : key;
    if (item && typeof item === "object" && !Array.isArray(item))
      flatten(item as Record<string, unknown>, path, out);
    else out.push([path, display(item)]);
  }
  return out;
}

export function parseLog(source: LogSource, index: number): LogLine {
  const text = source.text.replace(ansi, "").replace(/\r$/, "");
  const line: LogLine = {
    index,
    raw: source.text,
    text,
    at: source.at,
    label: source.label,
    message: text,
    fields: [],
  };
  const trimmed = text.trim();
  if (trimmed.startsWith("{") && trimmed.endsWith("}")) {
    try {
      const json = JSON.parse(trimmed);
      if (json && typeof json === "object" && !Array.isArray(json)) {
        line.json = json;
        const levelKey = levelKeys.find((k) => normalizeLevel(json[k]));
        const messageKey = messageKeys.find((k) => typeof json[k] === "string");
        const timeKey = timeKeys.find((k) => parseTime(json[k]) !== undefined);
        line.level = levelKey ? normalizeLevel(json[levelKey]) : undefined;
        line.message = messageKey ? String(json[messageKey]) : "";
        line.at = timeKey ? parseTime(json[timeKey]) : line.at;
        line.details = flatten(json);
        line.fields = line.details.filter(
          ([k]) => k !== levelKey && k !== messageKey && k !== timeKey,
        );
        return line;
      }
    } catch {
      // Not JSON; fall through to plain text.
    }
  }
  line.level = plainLevel(text);
  return line;
}

export function splitLog(
  log: string | undefined,
  base: Omit<LogSource, "text"> = {},
) {
  if (!log) return [];
  const lines = log.split("\n");
  if (lines[lines.length - 1] === "") lines.pop();
  return lines.map((text) => ({ ...base, text }));
}

export function createLogParser(parse = parseLog) {
  let previous = new Map<string, LogLine[]>();
  let nextIndex = 0;
  return (sources: LogSource[]) => {
    const current = new Map<string, LogLine[]>();
    const lines = sources.map((source) => {
      const key = JSON.stringify([source.at, source.label]) + source.text;
      const occurrences = current.get(key) ?? [];
      const line =
        previous.get(key)?.[occurrences.length] ?? parse(source, nextIndex++);
      if (!occurrences.length) current.set(key, occurrences);
      occurrences.push(line);
      return line;
    });
    previous = current;
    return lines;
  };
}

export interface LogMatcher {
  test(text: string): boolean;
  ranges(text: string): [number, number][];
}

export function logMatcher(
  query: string,
  regex: boolean,
): { matcher?: LogMatcher; error?: string } {
  if (!query) return {};
  if (regex) {
    if (query.length > 128)
      return { error: "Use at most 128 characters for a regular expression." };
    try {
      const pattern = RE2JS.compile(
        RE2JS.translateRegExp(query),
        RE2JS.CASE_INSENSITIVE,
      );
      return {
        matcher: {
          test: (text) => pattern.test(text),
          ranges(text) {
            const out: [number, number][] = [];
            const match = pattern.matcher(text);
            while (out.length < 64 && match.find()) {
              const start = match.start();
              const end = match.end();
              if (start === end) break;
              out.push([start, end]);
            }
            return out;
          },
        },
      };
    } catch {
      return {
        error: "Invalid or unsupported regular expression (RE2 syntax).",
      };
    }
  }
  const pattern = new RegExp(
    query.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    "gi",
  );
  return {
    matcher: {
      test(text) {
        pattern.lastIndex = 0;
        return pattern.test(text);
      },
      ranges(text) {
        const out: [number, number][] = [];
        pattern.lastIndex = 0;
        for (const m of text.matchAll(pattern)) {
          if (out.length === 64) break;
          out.push([m.index, m.index + m[0].length]);
        }
        return out;
      },
    },
  };
}

export function toJsonl(lines: LogLine[]) {
  return lines
    .map((l) =>
      JSON.stringify(
        l.json ?? {
          ...(l.at !== undefined && { time: new Date(l.at).toISOString() }),
          ...(l.level && { level: l.level }),
          ...(l.label && { output: l.label }),
          message: l.text,
        },
      ),
    )
    .join("\n");
}

export function toText(lines: LogLine[]) {
  return lines.map((l) => l.text).join("\n");
}
