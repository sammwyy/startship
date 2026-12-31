import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, expect, it, vi } from "vitest";
import { queries } from "../services/queries";
import type { GitHubWebhookDiagnostics } from "../services/types";
import { GitHubAppView } from "./GitHubAppView";

vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn() }),
}));

afterEach(() => vi.restoreAllMocks());

it("prioritizes manifest creation and keeps manual credentials collapsed", () => {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.githubApp().queryKey, {
    configured: false,
    has_client_secret: false,
    integrations: 0,
    webhook_url: "https://startship.example/api/webhooks/github/app",
    callback_url: "https://startship.example/api/integrations/github/callback",
    permissions: [],
    events: [],
  });
  client.setQueryData(queries.workspaces().queryKey, [
    { id: "w1", name: "Production" },
  ]);
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/system/github?workspace=w1"]}>
        <GitHubAppView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(
    screen.getByRole("button", { name: "Create GitHub App" }),
  ).toBeVisible();
  expect(
    screen.getByRole("button", { name: "Connect to workspace (optional)" }),
  ).toHaveTextContent("Production");
  expect(screen.getByLabelText("GitHub organization (optional)")).toBeVisible();
  const details = screen
    .getByText("Enter credentials manually")
    .closest("details")!;
  expect(details.open).toBe(false);
  expect(details.querySelector('[name="client_secret"]')).toBeInTheDocument();
  expect(details.querySelector('[name="private_key"]')).toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "Sync webhook URL" }),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "Check webhook delivery" }),
  ).not.toBeInTheDocument();
});

const expectedURL = "https://hooks.example.com/_public/webhooks/github/app";
const latestDelivery = {
  id: 135,
  delivered_at: "2025-09-20T10:30:00Z",
  event: "pull_request",
  action: "opened",
  status: "OK",
  status_code: 200,
  duration: 0.15,
  redelivery: true,
  succeeded: true,
};

function renderConfiguredApp() {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.githubApp().queryKey, {
    configured: true,
    slug: "startship",
    webhook_url: expectedURL,
    has_client_secret: true,
    callback_url: "https://startship.example/api/integrations/github/callback",
    integrations: 0,
    permissions: [],
    events: [],
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <GitHubAppView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return screen.getByRole("button", { name: "Check webhook delivery" });
}

it.each<{
  state: GitHubWebhookDiagnostics["status"];
  badge: string;
  guidance: string;
  outcome: string;
}>([
  {
    state: "mismatch",
    badge: "URL mismatch",
    guidance: "The past delivery may have targeted a different URL.",
    outcome: "HTTP 200 · OK",
  },
  {
    state: "delivery_failed",
    badge: "Delivery failed",
    guidance: "Check webhook secret sync and dashboard authentication.",
    outcome: "HTTP 401 · Unauthorized",
  },
  {
    state: "no_deliveries",
    badge: "No deliveries",
    guidance:
      "Check again after a push to a repository where the App is installed.",
    outcome: "No delivery history reported by GitHub.",
  },
  {
    state: "ok",
    badge: "Matched",
    guidance: "A past delivery does not verify today’s URL.",
    outcome: "HTTP 200 · OK",
  },
])(
  "shows the $state diagnostic after requesting it",
  async ({ state, badge, guidance, outcome }) => {
    const data: GitHubWebhookDiagnostics = {
      status: state,
      summary: "GitHub App webhook summary.",
      guidance,
      expected_url: expectedURL,
      github_url:
        state === "mismatch" ? "https://old.example.com/hook" : expectedURL,
      url_matches: state !== "mismatch",
      config_matches: state !== "mismatch",
      content_type: state === "mismatch" ? "form" : "json",
      insecure_ssl: "0",
      latest_delivery:
        state === "no_deliveries"
          ? null
          : state === "delivery_failed"
            ? {
                ...latestDelivery,
                status: "Unauthorized",
                status_code: 401,
                succeeded: false,
              }
            : latestDelivery,
    };
    const fetch = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(Response.json(data));
    const button = renderConfiguredApp();
    expect(fetch).not.toHaveBeenCalled();
    fireEvent.click(button);
    const card = within(
      await screen.findByRole("region", { name: "Webhook delivery check" }),
    );
    expect(fetch).toHaveBeenCalledExactlyOnceWith(
      "/api/system/github-app/webhook-diagnostics",
      expect.objectContaining({ method: "GET", body: undefined }),
    );
    for (const text of [
      badge,
      data.summary,
      guidance,
      outcome,
      "Expected by Startship",
      "Configured on GitHub",
      "Latest GitHub delivery",
    ]) {
      expect(card.getByText(text)).toBeVisible();
    }
    expect(card.queryByRole("button")).not.toBeInTheDocument();
    if (state === "mismatch") {
      expect(card.getByText(expectedURL)).toBeVisible();
      expect(card.getByText(data.github_url)).toBeVisible();
      expect(
        card.getByText("Content type: form (expected JSON)"),
      ).toBeVisible();
    }
    if (data.latest_delivery) {
      expect(card.getByText("pull_request · opened")).toBeVisible();
      expect(card.getByText("0.15 s")).toBeVisible();
      expect(card.getByText("Yes")).toBeVisible();
      expect(
        card.getByText(new Date(latestDelivery.delivered_at).toLocaleString()),
      ).toHaveAttribute("datetime", latestDelivery.delivered_at);
    }
  },
);

it("surfaces diagnostics API errors and leaves the check available to retry", async () => {
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    Response.json({ error: "GitHub API returned HTTP 403" }, { status: 502 }),
  );
  const button = renderConfiguredApp();
  fireEvent.click(button);
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "GitHub API returned HTTP 403",
  );
  expect(button).toBeEnabled();
  expect(
    screen.queryByRole("region", { name: "Webhook delivery check" }),
  ).not.toBeInTheDocument();
});

it("shows and syncs the configured GitHub App webhook, and reports a retry error", async () => {
  const webhook_url = "https://hooks.example.com/_public/webhooks/github/app";
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity } },
  });
  client.setQueryData(queries.githubApp().queryKey, {
    configured: true,
    slug: "startship",
    webhook_url,
    has_client_secret: true,
    callback_url: "https://startship.example/api/integrations/github/callback",
    integrations: 0,
    permissions: [],
    events: [],
  });
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(Response.json({ ok: true, webhook_url }))
    .mockResolvedValueOnce(
      Response.json({ error: "GitHub API returned HTTP 422" }, { status: 502 }),
    );
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <GitHubAppView />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(screen.getByLabelText("Webhook URL")).toHaveValue(webhook_url);
  expect(screen.getByLabelText("Webhook URL")).toHaveAttribute("readonly");
  expect(screen.getByRole("button", { name: "Test connection" })).toBeVisible();
  const button = screen.getByRole("button", { name: "Sync webhook URL" });
  fireEvent.click(button);
  expect(await screen.findByRole("status")).toHaveTextContent(
    `GitHub App webhook synced to ${webhook_url}`,
  );
  expect(fetch).toHaveBeenCalledWith(
    "/api/system/github-app/sync-webhook",
    expect.objectContaining({ method: "POST" }),
  );
  fireEvent.click(button);
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "GitHub API returned HTTP 422",
  );
  expect(screen.queryByRole("status")).not.toBeInTheDocument();
});
