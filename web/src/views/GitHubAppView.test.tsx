import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, expect, it, vi } from "vitest";
import { queries } from "../services/queries";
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
