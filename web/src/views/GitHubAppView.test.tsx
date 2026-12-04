import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { queries } from "../services/queries";
import { GitHubAppView } from "./GitHubAppView";

vi.mock("../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn() }),
}));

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
});
