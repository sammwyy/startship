import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { LogExplorer } from "./LogExplorer";
import { splitLog } from "../lib/logs";

const notify = vi.fn();
vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({
    run: (fn: () => Promise<void>) => fn(),
    notify,
  }),
}));
vi.mock("../providers/LiveProvider", () => ({
  useLiveStatus: () => "connected",
}));
afterEach(() => {
  cleanup();
  notify.mockReset();
});

const log = [
  '{"time":"2026-12-10T10:00:00Z","level":"info","msg":"server started","port":8080}',
  '{"time":"2026-12-10T10:00:01Z","level":"error","msg":"db timeout","db":{"host":"pg"}}',
  "[WARN] disk 91% full",
  "ERROR: request failed",
  "plain debug-free line",
].join("\n");

function view() {
  render(
    <LogExplorer sources={splitLog(log)} name="web" emptyMessage="Empty" />,
  );
  return screen.getByLabelText("Project logs");
}

describe("log explorer", () => {
  it("filters by severity and search, with highlighting", () => {
    const rows = view();
    expect(screen.getByText("5 lines")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^Error/ }));
    expect(screen.getByText("2 of 5 lines")).toBeTruthy();
    expect(rows.textContent).not.toContain("disk 91%");
    fireEvent.click(screen.getByRole("button", { name: "All" }));
    fireEvent.change(screen.getByLabelText("Search logs"), {
      target: { value: "disk" },
    });
    expect(screen.getByText("1 match")).toBeTruthy();
    expect(rows.querySelector("mark")?.textContent).toBe("disk");
    fireEvent.change(screen.getByLabelText("Search logs"), {
      target: { value: "pg" },
    });
    expect(rows.querySelector(".log-keys mark")?.textContent).toBe("pg");
  });
  it("toggles regex mode and flags invalid patterns", () => {
    view();
    const input = screen.getByLabelText("Search logs");
    fireEvent.click(
      screen.getByRole("button", { name: "Use regular expression" }),
    );
    fireEvent.change(input, { target: { value: "^(error|\\[warn)" } });
    expect(screen.getByText("2 matches")).toBeTruthy();
    fireEvent.change(input, { target: { value: "(" } });
    expect(screen.getByText("Invalid pattern")).toBeTruthy();
    expect(input.getAttribute("aria-invalid")).toBe("true");
  });
  it("jumps between errors", () => {
    const rows = view();
    expect(screen.getByText("2 errors")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Next error" }));
    expect(screen.getByText("1 / 2")).toBeTruthy();
    expect(rows.querySelector(".current")?.textContent).toContain("db timeout");
    fireEvent.click(screen.getByRole("button", { name: "Next error" }));
    expect(rows.querySelector(".current")?.textContent).toContain(
      "request failed",
    );
    fireEvent.click(screen.getByRole("button", { name: "Previous error" }));
    expect(screen.getByText("1 / 2")).toBeTruthy();
  });
  it("expands JSON rows into a copyable key-value inspector", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.assign(navigator, { clipboard: { writeText } });
    view();
    const row = screen.getByText("db timeout").closest("button")!;
    expect(row.getAttribute("aria-expanded")).toBe("false");
    expect(row.textContent).toContain("db.host=pg");
    fireEvent.click(row);
    expect(row.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Copy db.host" }));
    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith("pg"));
    fireEvent.click(screen.getByRole("button", { name: /^Warn/ }));
    fireEvent.click(screen.getByRole("button", { name: "Copy filtered" }));
    await vi.waitFor(() =>
      expect(writeText).toHaveBeenLastCalledWith("[WARN] disk 91% full"),
    );
  });
  it("shows the empty message when there is no output", () => {
    render(<LogExplorer sources={[]} name="web" emptyMessage="Nothing yet" />);
    expect(screen.getByText("Nothing yet")).toBeTruthy();
  });
});
