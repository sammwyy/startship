import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { Icon } from "./Icon";
import { ErrorMessage } from "./ui";
import { Popover } from "./Popover";
import { useUI } from "../providers/UIProvider";
import { useLiveStatus } from "../providers/LiveProvider";
import {
  createLogParser,
  logLevels,
  logMatcher,
  toJsonl,
  toText,
  type LogLevel,
  type LogLine,
  type LogMatcher,
  type LogSource,
} from "../lib/logs";

const levelLabels: Record<LogLevel, string> = {
  error: "Error",
  warn: "Warn",
  info: "Info",
  debug: "Debug",
};

function clock(at: number) {
  const d = new Date(at);
  const pad = (n: number, w = 2) => String(n).padStart(w, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`;
}

function Highlight({ text, matcher }: { text: string; matcher?: LogMatcher }) {
  const ranges = matcher?.ranges(text) ?? [];
  if (!ranges.length) return <>{text}</>;
  const parts = [];
  let last = 0;
  for (const [start, end] of ranges) {
    if (start > last) parts.push(text.slice(last, start));
    parts.push(<mark key={start}>{text.slice(start, end)}</mark>);
    last = end;
  }
  parts.push(text.slice(last));
  return <>{parts}</>;
}

function preview(fields: [string, string][]) {
  return fields
    .slice(0, 4)
    .map(([k, v]) => `${k}=${v.length > 40 ? `${v.slice(0, 39)}…` : v}`)
    .join("  ");
}

function LogRow({
  line,
  matcher,
  open,
  current,
  onToggle,
  onCopy,
}: {
  line: LogLine;
  matcher?: LogMatcher;
  open: boolean;
  current: boolean;
  onToggle: () => void;
  onCopy: (value: string, what: string) => void;
}) {
  const className = `log-entry${line.level ? ` level-${line.level}` : ""}${current ? " current" : ""}`;
  const meta = (
    <>
      <time
        className="log-time"
        title={line.at ? new Date(line.at).toLocaleString() : undefined}
      >
        {line.at ? clock(line.at) : ""}
      </time>
      <span className="log-level">
        {line.level && (
          <span className={`log-level-badge ${line.level}`}>
            {levelLabels[line.level]}
          </span>
        )}
      </span>
    </>
  );
  if (!line.json)
    return (
      <div className={`${className} log-plain`} data-index={line.index}>
        {meta}
        <span className="log-text">
          {line.label && <span className="log-output">{line.label}</span>}
          <Highlight text={line.text} matcher={matcher} />
        </span>
      </div>
    );
  return (
    <div
      className={`${className} log-structured${open ? " open" : ""}`}
      data-index={line.index}
    >
      <button
        type="button"
        className="log-summary"
        aria-expanded={open}
        onClick={onToggle}
      >
        {meta}
        <span className="log-text">
          <span className="log-message">
            <Highlight text={line.message || "—"} matcher={matcher} />
          </span>
          <span className="log-keys">
            <Highlight text={preview(line.fields)} matcher={matcher} />
          </span>
        </span>
      </button>
      {open && (
        <div className="log-inspector">
          <dl>
            {Object.keys(line.json).length === 0 && (
              <div>
                <dt>—</dt>
                <dd>Empty object</dd>
              </div>
            )}
            {line.details?.slice(0, 100).map(([key, value]) => (
              <div key={key}>
                <dt>{key}</dt>
                <dd>
                  <code>
                    <Highlight text={value} matcher={matcher} />
                  </code>
                  <button
                    type="button"
                    className="icon-button"
                    aria-label={`Copy ${key}`}
                    onClick={() => onCopy(value, key)}
                  >
                    <Icon name="copy" />
                  </button>
                </dd>
              </div>
            ))}
          </dl>
          {(line.details?.length ?? 0) > 100 && (
            <p>Showing the first 100 fields. Copy JSON for the full entry.</p>
          )}
          <button
            type="button"
            className="log-copy-json"
            onClick={() =>
              onCopy(JSON.stringify(line.json, null, 2), "JSON entry")
            }
          >
            <Icon name="copy" /> Copy JSON
          </button>
        </div>
      )}
    </div>
  );
}

function save(name: string, body: string, type: string) {
  const url = URL.createObjectURL(new Blob([body], { type }));
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}

export function LogExplorer({
  sources,
  name,
  emptyMessage,
  error,
  loading = false,
}: {
  sources: LogSource[];
  name: string;
  emptyMessage: string;
  error?: unknown;
  loading?: boolean;
}) {
  const ui = useUI();
  const liveStatus = useLiveStatus();
  const downloadId = useId();
  const rows = useRef<HTMLDivElement>(null);
  const [query, setQuery] = useState("");
  const [regex, setRegex] = useState(false);
  const [level, setLevel] = useState<LogLevel | "all">("all");
  const [wrap, setWrap] = useState(true);
  const [follow, setFollow] = useState(true);
  const [open, setOpen] = useState<Set<number>>(new Set());
  const [cursor, setCursor] = useState<number>();
  const [parse] = useState(() => createLogParser());
  const lines = useMemo(() => parse(sources), [parse, sources]);
  const {
    matcher,
    error: patternError,
    matches,
  } = useMemo(() => {
    const { matcher, error } = logMatcher(query, regex);
    const cache = new WeakMap<LogLine, boolean>();
    return {
      matcher,
      error,
      matches(line: LogLine) {
        if (!matcher) return true;
        const cached = cache.get(line);
        if (cached !== undefined) return cached;
        const result = matcher.test(line.text);
        cache.set(line, result);
        return result;
      },
    };
  }, [query, regex]);
  const counts = useMemo(() => {
    const out: Record<LogLevel, number> = {
      error: 0,
      warn: 0,
      info: 0,
      debug: 0,
    };
    for (const l of lines) if (l.level) out[l.level]++;
    return out;
  }, [lines]);
  const visible = useMemo(
    () =>
      lines.filter((l) => (level === "all" || l.level === level) && matches(l)),
    [lines, level, matches],
  );
  const errors = useMemo(
    () => visible.filter((l) => l.level === "error"),
    [visible],
  );
  const currentError = errors.findIndex((line) => line.index === cursor);
  const hasTime = lines.some((l) => l.at !== undefined);
  const hasLevel = lines.some((l) => l.level);
  const getItemKey = useCallback(
    (index: number) => visible[index].index,
    [visible],
  );
  const virtual = useVirtualizer({
    count: visible.length,
    getScrollElement: () => rows.current,
    getItemKey,
    estimateSize: () => 20,
    overscan: 8,
  });
  const totalHeight = virtual.getTotalSize();
  useEffect(() => {
    if (follow && visible.length) virtual.scrollToEnd();
  }, [follow, visible, virtual, totalHeight]);
  useEffect(() => {
    const ids = new Set(lines.map((line) => line.index));
    for (const id of virtual.itemSizeCache.keys()) {
      if (typeof id === "number" && !ids.has(id))
        virtual.itemSizeCache.delete(id);
    }
    setOpen((old) => {
      if (!old.size) return old;
      const next = new Set([...old].filter((id) => ids.has(id)));
      return next.size === old.size ? old : next;
    });
  }, [lines, virtual]);
  function jump(step: 1 | -1) {
    if (!errors.length) return;
    const next =
      currentError < 0
        ? step > 0
          ? 0
          : errors.length - 1
        : (currentError + step + errors.length) % errors.length;
    setFollow(false);
    setCursor(errors[next].index);
    virtual.scrollToIndex(visible.indexOf(errors[next]), { align: "center" });
  }
  function copy(value: string, what: string) {
    ui.run(async () => {
      await navigator.clipboard.writeText(value);
      ui.notify(`Copied ${what}`);
    });
  }
  function download(kind: "log" | "jsonl") {
    const stamp = new Date().toISOString().replace(/[:.]/g, "-");
    save(
      `${name}-${stamp}.${kind}`,
      (kind === "log" ? toText(visible) : toJsonl(visible)) + "\n",
      kind === "log" ? "text/plain" : "application/x-ndjson",
    );
  }
  const filtered = level !== "all" || !!matcher;
  return (
    <section className="panel log-panel project-log-panel log-explorer">
      <div className="log-explorer-bar" role="toolbar" aria-label="Log tools">
        <label className="log-search">
          <Icon name="search" />
          <input
            type="search"
            placeholder={regex ? "Regular expression" : "Search logs"}
            aria-label="Search logs"
            aria-invalid={!!patternError}
            title={
              patternError ?? (regex ? "RE2 regular expression" : undefined)
            }
            value={query}
            spellCheck={false}
            onChange={(e) => {
              setQuery(e.target.value);
              setCursor(undefined);
            }}
          />
          {query && (
            <span className="log-search-count" aria-live="polite">
              {patternError
                ? "Invalid pattern"
                : `${visible.length} ${visible.length === 1 ? "match" : "matches"}`}
            </span>
          )}
          <button
            type="button"
            className="log-regex"
            aria-pressed={regex}
            aria-label="Use regular expression"
            title="Use regular expression"
            onClick={() => setRegex(!regex)}
          >
            .*
          </button>
        </label>
        <div className="log-levels" role="group" aria-label="Severity">
          <button
            type="button"
            aria-pressed={level === "all"}
            onClick={() => setLevel("all")}
          >
            All
          </button>
          {logLevels.map((l) => (
            <button
              type="button"
              key={l}
              aria-pressed={level === l}
              className={`level-${l}`}
              onClick={() => {
                setLevel(level === l ? "all" : l);
                setCursor(undefined);
              }}
            >
              {levelLabels[l]}
              <span className="log-level-count">{counts[l]}</span>
            </button>
          ))}
        </div>
        <div className="log-error-nav" role="group" aria-label="Errors">
          <button
            type="button"
            className="icon-button"
            aria-label="Previous error"
            disabled={!errors.length}
            onClick={() => jump(-1)}
          >
            <Icon name="chevronUp" />
          </button>
          <span aria-live="polite">
            {errors.length
              ? currentError >= 0
                ? `${currentError + 1} / ${errors.length}`
                : `${errors.length} ${errors.length === 1 ? "error" : "errors"}`
              : "No errors"}
          </span>
          <button
            type="button"
            className="icon-button"
            aria-label="Next error"
            disabled={!errors.length}
            onClick={() => jump(1)}
          >
            <Icon name="chevron" />
          </button>
        </div>
        <div className="log-actions">
          <button
            type="button"
            className="log-toggle"
            aria-pressed={wrap}
            onClick={() => setWrap(!wrap)}
          >
            Wrap
          </button>
          <button
            type="button"
            className="log-toggle"
            aria-pressed={follow}
            onClick={() => setFollow(!follow)}
          >
            Follow
          </button>
          <button
            type="button"
            className="icon-button"
            aria-label="Copy filtered"
            title="Copy filtered"
            disabled={!visible.length}
            onClick={() =>
              copy(
                toText(visible),
                `${visible.length} ${visible.length === 1 ? "line" : "lines"}`,
              )
            }
          >
            <Icon name="copy" />
          </button>
          <Popover
            id={downloadId}
            label="Download"
            className="icon-button"
            disabled={!visible.length}
            trigger={<Icon name="download" />}
          >
            <button type="button" onClick={() => download("log")}>
              Download .log
            </button>
            <button type="button" onClick={() => download("jsonl")}>
              Download .jsonl
            </button>
          </Popover>
        </div>
      </div>
      <ErrorMessage error={error} />
      <div
        ref={rows}
        className={`log-rows${wrap ? "" : " log-no-wrap"}${hasTime ? " has-time" : ""}${hasLevel ? " has-level" : ""}`}
        role="log"
        aria-label="Project logs"
        aria-busy={loading}
      >
        {visible.length ? (
          <div style={{ height: totalHeight, position: "relative" }}>
            {virtual.getVirtualItems().map((item) => {
              const line = visible[item.index];
              return (
                <div
                  key={item.key}
                  ref={virtual.measureElement}
                  data-index={item.index}
                  style={{
                    position: "absolute",
                    inset: "0 0 auto",
                    transform: `translateY(${item.start}px)`,
                  }}
                >
                  <LogRow
                    line={line}
                    matcher={matcher}
                    open={open.has(line.index)}
                    current={cursor === line.index}
                    onCopy={copy}
                    onToggle={() =>
                      setOpen((old) => {
                        const next = new Set(old);
                        if (!next.delete(line.index)) next.add(line.index);
                        return next;
                      })
                    }
                  />
                </div>
              );
            })}
          </div>
        ) : (
          <p className="log-placeholder">
            {loading
              ? "Loading logs…"
              : lines.length
                ? "No lines match these filters."
                : emptyMessage}
          </p>
        )}
      </div>
      <div className="log-footer">
        <span>
          {!lines.length
            ? "No output yet"
            : filtered
              ? `${visible.length} of ${lines.length} lines`
              : `${lines.length} ${lines.length === 1 ? "line" : "lines"}`}
        </span>
        <span>
          {liveStatus !== "connected"
            ? "Live stream reconnecting…"
            : follow
              ? "Following latest output"
              : "Scroll paused"}
        </span>
      </div>
    </section>
  );
}
