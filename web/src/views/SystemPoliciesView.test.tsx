import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { request } from "../services/api";
import type { PlatformPolicies } from "../services/types";
import { SystemPoliciesView } from "./SystemPoliciesView";

const session = vi.hoisted(() => ({ user: { platform_admin: true } }));
vi.mock("../providers/SessionProvider", () => ({ useSession: () => session }));
vi.mock("../providers/LiveProvider", () => ({
  useLiveSubscription: () => undefined,
}));
vi.mock("../services/api", async (original) => ({
  ...(await original<typeof import("../services/api")>()),
  request: vi.fn(),
}));

describe("SystemPoliciesView", () => {
  let policies: PlatformPolicies;

  beforeEach(() => {
    session.user.platform_admin = true;
    policies = {
      git_source: { allow_local: false, allow_private_network: false },
      domains: {
        require_dns_verification: false,
        restrict_project_domains: true,
        admin_bypass: false,
      },
    };
    vi.mocked(request).mockImplementation(async (path, body, method) => {
      if (path === "system/policies" && method === "PUT") {
        policies = body as PlatformPolicies;
        return policies;
      }
      if (path === "system/policies") {
        return policies;
      }
      throw new Error(`unexpected request: ${method} ${path}`);
    });
  });

  it("lets Platform Admins toggle and save Git source and domain policies", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <SystemPoliciesView />
      </QueryClientProvider>,
    );

    const allowLocal = await screen.findByLabelText(/Allow host-local Git/i);
    const requireDNS = screen.getByLabelText(
      /Require DNS TXT challenge verification/i,
    );
    const adminBypass = screen.getByLabelText(
      /Allow Platform Admins to attach/i,
    );
    const save = screen.getByRole("button", { name: "Save policies" });
    expect(save).toBeDisabled();

    const user = userEvent.setup();
    await user.click(allowLocal);
    await user.click(requireDNS);
    await user.click(adminBypass);
    expect(save).toBeEnabled();

    await user.click(save);
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "system/policies",
        {
          git_source: { allow_local: true, allow_private_network: false },
          domains: {
            require_dns_verification: true,
            restrict_project_domains: true,
            admin_bypass: true,
          },
        },
        "PUT",
      ),
    );
  });
});
