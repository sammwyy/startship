import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { ProtectionCard } from "./ProtectionCard";

const request = vi.hoisted(() => vi.fn());
vi.mock("../../services/api", () => ({ request }));

it("uses custom menus to configure route protection independently for previews", async () => {
  const environment = "projects/demo/environments/staging";
  const previews = "projects/demo/previews/protection";
  const initial = {
    mode: "off",
    version: "",
    editable: true,
    password_configured: false,
    bypass_token_configured: false,
    public_paths: [],
  };
  request.mockImplementation(async (_path, body, method) =>
    method === "PUT" ? { ...initial, ...body, version: "saved" } : initial,
  );
  const user = userEvent.setup();
  const onSave = vi.fn();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ProtectionCard
        projectId="demo"
        environmentPath={environment}
        environmentName="Staging"
        onSave={onSave}
      />
    </QueryClientProvider>,
  );
  await screen.findByRole("button", { name: "Protection mode" });
  expect(request).toHaveBeenCalledWith(`${environment}/protection`);
  await user.click(screen.getByRole("button", { name: "Protection scope" }));
  await user.click(screen.getByRole("option", { name: "All Branch Previews" }));
  await user.click(
    await screen.findByRole("button", { name: "Protection mode" }),
  );
  await user.click(screen.getByRole("option", { name: "Password" }));
  await user.type(
    screen.getByLabelText("Deployment password"),
    "test-password",
  );
  await user.type(
    screen.getByLabelText("Bypass token (optional)"),
    "test-bypass-token",
  );
  await user.type(
    screen.getByLabelText("Public paths (optional)"),
    "/api/webhooks/*",
  );
  await user.click(screen.getByRole("button", { name: "Save protection" }));
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      previews,
      {
        version: "",
        mode: "password",
        password: "test-password",
        bypass_token: "test-bypass-token",
        public_paths: ["/api/webhooks/*"],
      },
      "PUT",
    ),
  );
  expect(onSave).toHaveBeenCalledWith("Deployment protection saved");
});
