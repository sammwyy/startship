import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { LiveMessage } from "../../services/live";
import type {
  CapturedRequestSummary,
  RequestsSnapshot,
} from "../../services/types";
import { matchesRequest, RequestsPanel, RequestsView } from "./RequestsView";
import { useProject } from "../../layouts/ProjectLayout";

const requestMock = vi.hoisted(() => vi.fn());
const live = vi.hoisted(() => ({
  listener: undefined as undefined | ((m: LiveMessage) => void),
  spec: undefined as unknown,
  unsubscribe: vi.fn(),
  connection: {
    subscribe: (spec: unknown, listener: (m: LiveMessage) => void) => {
      live.spec = spec;
      live.listener = listener;
      return live.unsubscribe;
    },
  },
}));
vi.mock("../../services/api", () => ({ request: requestMock }));
vi.mock("../../layouts/ProjectLayout", () => ({ useProject: vi.fn() }));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: () => <h1>Requests</h1>,
}));
vi.mock("../../providers/LiveProvider", () => ({
  useLiveStatus: () => "connected",
  useLiveConnection: () => live.connection,
}));

function summary(
  over: Partial<CapturedRequestSummary> = {},
): CapturedRequestSummary {
  return {
    id: "1-a",
    seq: 1,
    at: "2026-12-09T10:00:00Z",
    project_id: "p1",
    environment_id: "e1",
    method: "GET",
    scheme: "https",
    host: "web.test",
    path: "/health",
    status: 200,
    duration_ms: 1.5,
    request_size: 0,
    response_size: 2,
    ...over,
  };
}
function snapshot(over: Partial<RequestsSnapshot> = {}): RequestsSnapshot {
  return {
    environment_id: "e1",
    enabled: true,
    capture_bodies: true,
    capacity: 3,
    body_limit: 8192,
    can_manage: true,
    can_replay: true,
    requests: [
      summary(),
      summary({
        id: "2-b",
        seq: 2,
        method: "POST",
        path: "/orders",
        query: "token=%5Bredacted%5D",
        status: 502,
        request_size: 9,
      }),
    ],
    ...over,
  };
}
const emit = (type: LiveMessage["type"], data?: unknown, error?: string) =>
  act(() =>
    live.listener!({ type, id: "sub-1", topic: "requests", data, error }),
  );
const renderPanel = () =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <RequestsPanel projectId="p1" environmentId="e1" />
    </QueryClientProvider>,
  );
const bodyRows = () => screen.getAllByRole("row").slice(1);

beforeEach(() => {
  requestMock.mockReset();
  live.listener = undefined;
});

describe("RequestsPanel", () => {
  it("subscribes over the live socket, applies appends and filters", () => {
    renderPanel();
    expect(live.spec).toEqual({
      topic: "requests",
      project_id: "p1",
      environment_id: "e1",
    });
    emit("snapshot", snapshot());
    expect(bodyRows()).toHaveLength(2);
    expect(bodyRows()[0]).toHaveTextContent("/orders?token=%5Bredacted%5D");

    emit("append", [
      summary({
        id: "3-c",
        seq: 3,
        method: "DELETE",
        path: "/orders/7",
        status: 404,
      }),
      summary({ id: "4-d", seq: 4, path: "/ping", replay_of: "1-a" }),
    ]);
    // Capacity 3 keeps the newest entries only.
    expect(bodyRows()).toHaveLength(3);
    expect(screen.queryByText("/health")).not.toBeInTheDocument();
    expect(bodyRows()[0]).toHaveTextContent("Replay");

    fireEvent.change(screen.getByLabelText("Status"), {
      target: { value: "4xx" },
    });
    expect(bodyRows()).toHaveLength(1);
    expect(bodyRows()[0]).toHaveTextContent("/orders/7");
    fireEvent.change(screen.getByLabelText("Status"), {
      target: { value: "" },
    });
    fireEvent.change(screen.getByLabelText("Method"), {
      target: { value: "POST" },
    });
    fireEvent.change(screen.getByLabelText("Path"), {
      target: { value: "TOKEN" },
    });
    expect(bodyRows()).toHaveLength(1);
    fireEvent.change(screen.getByLabelText("Path"), {
      target: { value: "nothing" },
    });
    expect(
      screen.getByText("No captured requests match these filters."),
    ).toBeInTheDocument();
  });

  it("opens the detail drawer, copies cURL and replays", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.assign(navigator, { clipboard: { writeText } });
    requestMock.mockImplementation((path: string, _body, method) => {
      if (method === "POST")
        return Promise.resolve({
          status: 201,
          duration_ms: 4,
          headers: [],
          request_id: "5-e",
        });
      return Promise.resolve({
        ...snapshot().requests[1],
        proto: "HTTP/1.1",
        client_ip: "203.0.113.9",
        request_headers: [
          { name: "Authorization", value: "[redacted]", redacted: true },
          { name: "Content-Type", value: "application/json" },
        ],
        response_headers: [],
        request_body: { encoding: "text", data: '{"qty":1}', size: 9 },
        curl: "curl -X POST 'https://web.test/orders'",
        path_requested: path,
      });
    });
    renderPanel();
    emit("snapshot", snapshot());
    fireEvent.click(bodyRows()[0]);
    const drawer = await screen.findByRole("dialog");
    expect(requestMock).toHaveBeenCalledWith(
      "projects/p1/environments/e1/requests/2-b",
      undefined,
      "GET",
      expect.anything(),
    );
    expect(await within(drawer).findByText("203.0.113.9")).toBeInTheDocument();
    expect(within(drawer).getByText("redacted")).toBeInTheDocument();
    expect(within(drawer).getByText(/"qty": 1/)).toBeInTheDocument();
    expect(within(drawer).getByText("Response body")).toBeInTheDocument();

    await act(async () =>
      fireEvent.click(within(drawer).getByText("Copy as cURL")),
    );
    expect(writeText).toHaveBeenCalledWith(
      "curl -X POST 'https://web.test/orders'",
    );
    expect(within(drawer).getByText("Copied")).toBeInTheDocument();

    await act(async () => fireEvent.click(within(drawer).getByText("Replay")));
    expect(requestMock).toHaveBeenCalledWith(
      "projects/p1/environments/e1/requests/2-b/replay",
      undefined,
      "POST",
    );
    expect(within(drawer).getByText("201")).toBeInTheDocument();
    expect(
      within(drawer).getByText("Open captured replay"),
    ).toBeInTheDocument();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("disables replay with the reason when the capture is incomplete", async () => {
    requestMock.mockResolvedValue({
      ...snapshot().requests[1],
      proto: "HTTP/1.1",
      request_headers: [],
      response_headers: [],
      curl: "curl",
      replay_blocker: "The request had a body, but body capture was off.",
    });
    renderPanel();
    emit("snapshot", snapshot({ capture_bodies: false }));
    fireEvent.click(bodyRows()[0]);
    const drawer = await screen.findByRole("dialog");
    expect(await within(drawer).findByText("Replay")).toBeDisabled();
    expect(
      within(drawer).getByText(
        "Replay unavailable: The request had a body, but body capture was off.",
      ),
    ).toBeInTheDocument();
    expect(
      within(drawer).getAllByText("Body capture is off for this environment"),
    ).toHaveLength(2);
  });

  it("hides replay and capture controls without rights", async () => {
    requestMock.mockResolvedValue({
      ...snapshot().requests[0],
      proto: "HTTP/1.1",
      request_headers: [],
      response_headers: [],
      curl: "curl",
    });
    renderPanel();
    emit("snapshot", snapshot({ can_manage: false, can_replay: false }));
    expect(screen.queryByLabelText("Capture requests")).not.toBeInTheDocument();
    fireEvent.click(bodyRows()[1]);
    const drawer = await screen.findByRole("dialog");
    await within(drawer).findByText("Copy as cURL");
    expect(within(drawer).queryByText("Replay")).not.toBeInTheDocument();
  });

  it("toggles capture and clears through the API", async () => {
    requestMock.mockResolvedValue({});
    renderPanel();
    emit("snapshot", snapshot({ enabled: false, requests: [] }));
    expect(screen.getByText("Request capture is off")).toBeInTheDocument();
    expect(screen.getByLabelText(/Include bodies/)).toBeDisabled();
    await act(async () =>
      fireEvent.click(screen.getByLabelText("Capture requests")),
    );
    expect(requestMock).toHaveBeenCalledWith(
      "projects/p1/environments/e1/requests",
      { enabled: true },
      "PUT",
    );
    emit("snapshot", snapshot({ capture_bodies: false }));
    await act(async () =>
      fireEvent.click(screen.getByLabelText(/Include bodies/)),
    );
    expect(requestMock).toHaveBeenLastCalledWith(
      "projects/p1/environments/e1/requests",
      { capture_bodies: true },
      "PUT",
    );
    await act(async () => fireEvent.click(screen.getByText("Clear")));
    expect(requestMock).toHaveBeenLastCalledWith(
      "projects/p1/environments/e1/requests",
      undefined,
      "DELETE",
    );
  });

  it("shows live errors", () => {
    renderPanel();
    emit("error", undefined, "forbidden");
    expect(
      screen.getByText(
        "You do not have access to requests for this environment.",
      ),
    ).toBeInTheDocument();
  });
});

describe("RequestsView", () => {
  it("guards on environment traffic access", () => {
    vi.mocked(useProject).mockReturnValue({
      project: { id: "p1" },
      environment: { id: "e1", traffic_view: false },
      environmentsPending: false,
    } as never);
    render(<RequestsView />);
    expect(screen.getByText("No access to requests")).toBeInTheDocument();
  });
});

describe("matchesRequest", () => {
  it("matches method, status class and path or query", () => {
    const r = summary({ method: "POST", status: 503, query: "page=2" });
    expect(matchesRequest(r, { method: "POST", status: "5xx", path: "" })).toBe(
      true,
    );
    expect(matchesRequest(r, { method: "GET", status: "", path: "" })).toBe(
      false,
    );
    expect(matchesRequest(r, { method: "", status: "4xx", path: "" })).toBe(
      false,
    );
    expect(matchesRequest(r, { method: "", status: "", path: "PAGE=2" })).toBe(
      true,
    );
  });
});
