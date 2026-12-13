import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { DeploymentEnvironment } from "../../services/types";
import { RoutingRulesPanel } from "./RoutingRulesPanel";

const { request } = vi.hoisted(() => ({ request: vi.fn() }));
vi.mock("../../services/api", () => ({ request }));
vi.mock("../../providers/LiveProvider", () => ({
  useLiveSubscription: () => null,
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({ notify: vi.fn(), run: (fn: () => Promise<void>) => fn() }),
}));

it("saves a redirect and header preset for the selected environment and tests a path", async () => {
  const endpoint = "projects/web/environments/staging/routing-rules";
  const client = new QueryClient();
  request.mockImplementation(async (path, body, method) => {
    if (path === `${endpoint}/test`)
      return { redirect: { status: 302, location: "/blog/new" }, headers: [] };
    if (method === "PUT")
      return { rules: body.rules, version: "saved", can_manage: true };
    return { rules: [], version: "initial", can_manage: true };
  });
  render(
    <QueryClientProvider client={client}>
      <RoutingRulesPanel
        projectId="web"
        environment={
          { id: "staging", name: "Staging" } as DeploymentEnvironment
        }
      />
    </QueryClientProvider>,
  );
  fireEvent.click(await screen.findByRole("button", { name: "Add redirect" }));
  fireEvent.change(screen.getByLabelText("Match path"), {
    target: { value: "/old" },
  });
  fireEvent.change(screen.getByLabelText("Destination"), {
    target: { value: "/blog/new" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Add rule" }));
  await screen.findByText("/old");
  const redirect = {
    kind: "redirect",
    match: "exact",
    path: "/old",
    target: "/blog/new",
    status: 302,
    preserve_query: false,
  };
  expect(request).toHaveBeenCalledWith(
    endpoint,
    { version: "initial", rules: [redirect] },
    "PUT",
  );
  fireEvent.click(screen.getByRole("button", { name: "Response Headers" }));
  fireEvent.click(screen.getByRole("button", { name: "No-Index" }));
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      endpoint,
      {
        version: "saved",
        rules: [
          redirect,
          {
            kind: "header",
            match: "prefix",
            path: "/",
            action: "set",
            name: "X-Robots-Tag",
            value: "noindex",
          },
        ],
      },
      "PUT",
    ),
  );
  fireEvent.change(screen.getByLabelText("Request path"), {
    target: { value: "/old?a=1" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Test path" }));
  await screen.findByText("302");
  expect(screen.getByText("/blog/new")).toBeInTheDocument();
  expect(request).toHaveBeenCalledWith(`${endpoint}/test`, {
    path: "/old?a=1",
    method: "GET",
  });
});
