import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { request } from "../services/api";
import { applyLiveMessage } from "../services/live";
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
    vi.mocked(request).mockClear();
    session.user.platform_admin = true;
    policies = {
      security: { require_totp: false },
      git_source: { allow_local: false, allow_private_network: false },
      domains: {
        require_dns_verification: false,
        restrict_project_domains: true,
        admin_bypass: false,
      },
    };
    vi.mocked(request).mockImplementation(async (path, body, method) => {
      if (path === "system/policies" && method === "PUT") {
        const changes = body as {
          git_source?: Partial<PlatformPolicies["git_source"]>;
          domains?: Partial<PlatformPolicies["domains"]>;
          security?: Partial<PlatformPolicies["security"]>;
        };
        policies = {
          security: { ...policies.security, ...changes.security },
          git_source: { ...policies.git_source, ...changes.git_source },
          domains: { ...policies.domains, ...changes.domains },
        };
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
          git_source: { allow_local: true },
          domains: {
            require_dns_verification: true,
            admin_bypass: true,
          },
        },
        "PUT",
      ),
    );
  });

  it("uses a settings stack for policy panels and groups their options", async () => {
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <SystemPoliciesView />
      </QueryClientProvider>,
    );

    const security = await screen.findByRole("region", {
      name: "Sign-in security",
    });
    const git = screen.getByRole("region", { name: "Git source policy" });
    const domains = screen.getByRole("region", { name: "Domain policy" });
    const stack = security.closest("form");
    expect(stack).toHaveClass("settings-stack");
    expect(git.parentElement).toBe(stack);
    expect(domains.parentElement).toBe(stack);
    for (const [section, name, count] of [
      [git, "Git source policy", 2],
      [domains, "Domain policy", 3],
    ] as const) {
      const options = within(section).getByRole("group", { name });
      expect(options).toHaveClass("check-options");
      expect(within(options).getAllByRole("checkbox")).toHaveLength(count);
    }
  });

  it("shows live changes while editing and saves only the local changes", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <SystemPoliciesView />
      </QueryClientProvider>,
    );

    const allowLocal = await screen.findByLabelText(/Allow host-local Git/i);
    const allowPrivate = screen.getByLabelText(/Allow private-network/i);
    const requireDNS = screen.getByLabelText(
      /Require DNS TXT challenge verification/i,
    );
    const restrictDomains = screen.getByLabelText(
      /Restrict projects to domains/i,
    );
    const user = userEvent.setup();
    await user.click(allowLocal);
    await user.click(allowPrivate);
    await user.click(allowPrivate);

    policies = {
      ...policies,
      git_source: { ...policies.git_source, allow_private_network: true },
      domains: { ...policies.domains, require_dns_verification: true },
    };
    const spec = { topic: "system_policies" } as const;
    act(() =>
      applyLiveMessage(client, spec, {
        type: "snapshot",
        id: "policies",
        topic: spec.topic,
        data: policies,
      }),
    );
    await waitFor(() => expect(allowPrivate).toBeChecked());
    expect(requireDNS).toBeChecked();
    expect(allowLocal).toBeChecked();

    policies = {
      ...policies,
      domains: { ...policies.domains, restrict_project_domains: false },
    };
    expect(restrictDomains).toBeChecked();
    const save = screen.getByRole("button", { name: "Save policies" });
    await user.click(save);
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Save policies" }),
      ).toBeDisabled(),
    );
    expect(request).toHaveBeenCalledWith(
      "system/policies",
      { git_source: { allow_local: true } },
      "PUT",
    );
    expect(allowLocal).toBeChecked();
    expect(allowPrivate).toBeChecked();
    expect(requireDNS).toBeChecked();
    expect(restrictDomains).not.toBeChecked();
  });

  it.each([
    { admin: false, enabled: false },
    { admin: true, enabled: true },
  ])(
    "does not request impact with admin=$admin and policy enabled=$enabled",
    async ({ admin, enabled }) => {
      session.user.platform_admin = admin;
      policies.security.require_totp = enabled;
      render(
        <QueryClientProvider client={new QueryClient()}>
          <SystemPoliciesView />
        </QueryClientProvider>,
      );
      const control = await screen.findByLabelText(
        "Require two-factor authentication",
      );
      const user = userEvent.setup();
      if (admin) {
        await user.click(control);
        await user.click(screen.getByRole("button", { name: "Save policies" }));
        await waitFor(() =>
          expect(request).toHaveBeenCalledWith(
            "system/policies",
            { security: { require_totp: false } },
            "PUT",
          ),
        );
      } else {
        expect(control).toBeDisabled();
        expect(
          screen.queryByRole("button", { name: "Save policies" }),
        ).toBeNull();
      }
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(vi.mocked(request).mock.calls.map(([path]) => path)).not.toContain(
        "system/totp-impact",
      );
    },
  );

  it("saves the two-factor requirement without changing other policies", async () => {
    let previewRequests = 0;
    let finishPreview!: () => void;
    const previewPending = new Promise<void>((resolve) => {
      finishPreview = resolve;
    });
    const defaultRequest = vi.mocked(request).getMockImplementation()!;
    vi.mocked(request).mockImplementation(
      async (path, body, method, signal) => {
        if (path === "system/totp-impact") {
          if (++previewRequests > 1) throw new Error("preview unavailable");
          await previewPending;
          return {
            users_needing_enrollment: 8,
            tokens_newly_blocked: 5,
            tokens_used_recently: 2,
          };
        }
        return defaultRequest(path, body, method, signal);
      },
    );
    Object.defineProperty(HTMLDialogElement.prototype, "showModal", {
      configurable: true,
      value: function (this: HTMLDialogElement) {
        this.setAttribute("open", "");
      },
    });
    render(
      <QueryClientProvider client={new QueryClient()}>
        <SystemPoliciesView />
      </QueryClientProvider>,
    );
    const control = await screen.findByLabelText(
      "Require two-factor authentication",
    );
    expect(control).not.toBeChecked();
    const user = userEvent.setup();
    await user.click(control);
    expect(screen.getByRole("note")).toHaveTextContent(/API and MCP/);
    expect(previewRequests).toBe(0);
    await user.click(screen.getByRole("button", { name: "Save policies" }));
    const dialog = screen.getByRole("dialog", {
      name: "Require two-factor authentication?",
    });
    expect(within(dialog).getByText("Checking impact…")).toBeVisible();
    finishPreview();
    expect(
      (await within(dialog).findByText("Users who need to enroll"))
        .nextElementSibling,
    ).toHaveTextContent("8");
    expect(
      within(dialog).getByText("Personal tokens that would stop working")
        .nextElementSibling,
    ).toHaveTextContent("5");
    expect(
      within(dialog).getByText("Of those, used in the last 7 days")
        .nextElementSibling,
    ).toHaveTextContent("2");
    expect(dialog).toHaveTextContent(/does not identify which automations/);
    expect(request).not.toHaveBeenCalledWith(
      "system/policies",
      expect.anything(),
      "PUT",
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(dialog).not.toBeInTheDocument();
    expect(request).not.toHaveBeenCalledWith(
      "system/policies",
      expect.anything(),
      "PUT",
    );
    await user.click(screen.getByRole("button", { name: "Save policies" }));
    expect(
      await within(screen.getByRole("dialog")).findByText(
        "Impact preview unavailable.",
      ),
    ).toBeVisible();
    await user.click(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Require two-factor authentication",
      }),
    );
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "system/policies",
        { security: { require_totp: true } },
        "PUT",
      ),
    );
    delete (HTMLDialogElement.prototype as Partial<HTMLDialogElement>)
      .showModal;
  });
});
