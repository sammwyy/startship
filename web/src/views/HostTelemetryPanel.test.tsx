import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { LiveProvider } from "../providers/LiveProvider";
import { UIProvider } from "../providers/UIProvider";
import { request } from "../services/api";
import { HostTelemetryPanel } from "./HostTelemetryPanel";

vi.mock("../services/api", async (original) => ({
  ...(await original<typeof import("../services/api")>()),
  request: vi.fn(),
}));

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.mocked(request).mockReset();
});

function renderPanel() {
  let socket: Socket;
  class Socket {
    static OPEN = 1;
    readyState = 1;
    send = vi.fn();
    close = vi.fn();
    onmessage?: (event: { data: string }) => void;
    constructor() {
      socket = this;
    }
    receive(message: object) {
      this.onmessage?.({ data: JSON.stringify(message) });
    }
  }
  vi.stubGlobal("WebSocket", Socket);
  render(
    <QueryClientProvider client={new QueryClient()}>
      <LiveProvider>
        <UIProvider>
          <HostTelemetryPanel />
        </UIProvider>
      </LiveProvider>
    </QueryClientProvider>,
  );
  act(() => socket.receive({ type: "ready" }));
  const { id, topic, type } = socket!.send.mock.calls
    .map(([msg]) => JSON.parse(msg as string))
    .find((message) => message.topic === "system_telemetry");
  expect({ type, topic }).toEqual({
    type: "subscribe",
    topic: "system_telemetry",
  });
  expect(
    socket!.send.mock.calls.map(([msg]) => JSON.parse(msg as string)),
  ).toContainEqual(
    expect.objectContaining({
      type: "subscribe",
      topic: "metrics",
      node_id: "local",
    }),
  );
  return (data: object) =>
    act(() => socket.receive({ id, topic, type: "snapshot", data }));
}

it("renders successive WebSocket samples and labeled storage and owner rows without HTTP", () => {
  const snapshot = renderPanel();
  const first = {
    cpu_percent: 23.5,
    at: "2026-12-03T10:00:00Z",
    disk: { used_bytes: 1024 ** 3, total_bytes: 4 * 1024 ** 3 },
    memory: { used_bytes: 1024 ** 3, total_bytes: 2 * 1024 ** 3 },
  };
  const docker = {
    at: first.at,
    storage: [
      {
        type: "Images",
        size_bytes: 2 * 1024 ** 3,
        reclaimable_bytes: 1024 ** 3,
      },
    ],
    builder_cache: null,
    containers: [
      {
        name: "worker",
        owner: "Payments",
        owner_type: "Project",
        cpu_percent: 19.3,
        memory_bytes: 2048,
      },
    ],
  };
  snapshot({ disk_path: "/host", history: [first], docker });
  expect(screen.getByText("23.5%")).toBeVisible();
  expect(screen.getByText("1 GiB / 4 GiB · /host")).toBeVisible();
  expect(
    within(screen.getByRole("row", { name: /worker/ })).getByText(/Payments/),
  ).toBeVisible();
  expect(
    within(screen.getByRole("row", { name: /Images/ })).getByText("1 GiB"),
  ).toBeVisible();
  snapshot({
    disk_path: "/host",
    history: [
      first,
      { ...first, at: "2026-12-03T10:00:02Z", cpu_percent: 28.5 },
    ],
    docker,
  });
  expect(screen.getByText("28.5%")).toBeVisible();
  const chart = screen.getByRole("img", { name: "CPU usage history" });
  expect(
    chart.querySelector(".telemetry-chart-line")?.getAttribute("d"),
  ).toContain("L");
  expect(chart.querySelector("circle")).toBeNull();
  expect(request).not.toHaveBeenCalled();
});

it("prunes only after confirmation and reports reclaimed bytes", async () => {
  HTMLDialogElement.prototype.showModal = function () {
    this.setAttribute("open", "");
  };
  HTMLDialogElement.prototype.close = function () {
    this.removeAttribute("open");
  };
  vi.mocked(request).mockResolvedValue({ reclaimed_bytes: 1024 ** 2 });
  renderPanel();
  const user = userEvent.setup();
  const open = screen.getByRole("button", { name: "Prune unused" });
  await user.click(open);
  const dialog = screen.getByRole("dialog", {
    name: "Prune unused Docker data?",
  });
  expect(dialog).toHaveTextContent("Containers and volumes are never deleted.");
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(request).not.toHaveBeenCalled();
  await user.click(open);
  await user.click(screen.getByRole("button", { name: "Prune unused data" }));
  expect(request).toHaveBeenCalledExactlyOnceWith("system/prune", {
    confirm: true,
  });
  expect(await screen.findByText("Reclaimed 1 MiB")).toBeVisible();
});
