import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, request } from "../services/api";
import { OnboardingView } from "./OnboardingView";

const state = vi.hoisted(() => ({
  tokenRequired: true,
  startOnboarding: vi.fn(),
  refreshSession: vi.fn(),
  completeOnboarding: vi.fn(),
}));
vi.mock("../providers/SessionProvider", () => ({ useSession: () => state }));
vi.mock("../services/api", async (original) => ({
  ...(await original<typeof import("../services/api")>()),
  request: vi.fn(),
}));

const token = "ABCD-EFGH-JKLM-NPQR";
const found = {
  network: {
    interfaces: [
      { name: "tailscale0", kind: "tailscale", addresses: ["100.64.1.2"] },
      { name: "eth0", kind: "lan", addresses: ["192.168.1.2"] },
    ],
    cloudflared_cli: true,
    cloudflared_running: false,
  },
  recommendation: {
    exposure: "vpn",
    interface: "tailscale0",
    reason: "Private network found.",
  },
  suggested_public_url: "https://hooks.example.com",
  default_port: "9000",
};

function Location() {
  return <output>{useLocation().pathname}</output>;
}
function start() {
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <MemoryRouter>
        <OnboardingView />
        <Location />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return userEvent.setup();
}
type Interaction = ReturnType<typeof start>;
function field(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}
const click = (user: Interaction, name: string) =>
  user.click(screen.getByRole("button", { name }));
async function verify(user: Interaction) {
  field("Setup code", token);
  await click(user, "Continue");
  await screen.findByRole("heading", { name: "Create the administrator" });
}
function account() {
  field("Username", "admin");
  field("Display name", "Ada");
  field("Password", "demo-password");
  field("Repeat password", "demo-password");
}
async function create(user: Interaction) {
  if (state.tokenRequired) await verify(user);
  account();
  await click(user, "Continue");
  await click(user, "Create account");
  await screen.findByRole("heading", { name: "Protect your account" });
}

beforeEach(() => {
  vi.resetAllMocks();
  state.tokenRequired = true;
  state.refreshSession.mockResolvedValue(undefined);
  vi.mocked(request).mockImplementation(async (path) => {
    switch (path) {
      case "setup/verify":
        return { ok: true, ...found };
      case "setup":
        return { workspace_id: "personal" };
      case "system/network-detect?mode=solo":
        return found;
      case "totp/enroll":
        return { secret: "test-key", qr_png: "" };
      case "system/policies":
        return { security: { require_totp: false } };
      case "system/dashboard":
        return { dashboard_listen: [":9100"] };
      case "system/router":
        return { enabled: false, http_listen: [":80"], https_listen: [":443"] };
      case "system/acme":
        return { email: "", directory_url: "https://acme.example.com" };
      case "system/github-app/manifest":
        return { url: "https://github.com/settings/apps/new", manifest: {} };
      default:
        return {};
    }
  });
});

describe("first-run onboarding", () => {
  it("surfaces an invalid code and permits verification with a corrected code", async () => {
    vi.mocked(request).mockRejectedValueOnce(
      new ApiError("invalid setup code", 401),
    );
    const user = start();
    expect(
      screen.getByText(/Run.*on the server to view or regenerate it/),
    ).toBeVisible();
    await click(user, "Continue");
    expect(request).not.toHaveBeenCalled();
    field("Setup code", "wrong");
    await click(user, "Continue");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "invalid setup code",
    );
    await verify(user);
    expect(request).toHaveBeenLastCalledWith("setup/verify", { token });
  });

  it("validates email, password match and password byte bounds", async () => {
    state.tokenRequired = false;
    const user = start();
    account();
    expect(screen.getByLabelText("Personal workspace name")).toHaveValue(
      "Ada's Workspace",
    );
    field("Email (optional)", "not-an-email");
    await click(user, "Continue");
    expect(screen.getByLabelText("Email (optional)")).toBeInvalid();
    field("Email (optional)", "");
    field("Repeat password", "different");
    await click(user, "Continue");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Passwords do not match.",
    );
    for (const password of ["short", "é".repeat(37)]) {
      field("Password", password);
      field("Repeat password", password);
      await click(user, "Continue");
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Password must be 8–72 bytes.",
      );
    }
    expect(request).not.toHaveBeenCalled();
  });

  it.each(["solo", "team"])(
    "creates the account and workspace with the %s preset",
    async (mode) => {
      const user = start();
      await verify(user);
      account();
      field("Email (optional)", "ada@example.com");
      field("Personal workspace name", "My deployments");
      await click(user, "Continue");
      await user.click(
        screen.getByRole("radio", {
          name: mode === "solo" ? /Just me/ : /With a team/,
        }),
      );
      expect(screen.getByText(/These are just starting presets/)).toBeVisible();
      await click(user, "Create account");
      expect(request).toHaveBeenLastCalledWith("setup", {
        token,
        username: "admin",
        display_name: "Ada",
        email: "ada@example.com",
        password: "demo-password",
        workspace_name: "My deployments",
        mode,
      });
      expect(
        await screen.findByRole("heading", { name: "Protect your account" }),
      ).toBeVisible();
      expect(state.startOnboarding).toHaveBeenCalledOnce();
      expect(state.refreshSession).toHaveBeenCalledOnce();
    },
  );

  it("retries a failed session refresh without resubmitting setup", async () => {
    state.refreshSession.mockRejectedValueOnce(
      new Error("Temporary connection issue"),
    );
    const user = start();
    await verify(user);
    account();
    await click(user, "Continue");
    await click(user, "Create account");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Temporary connection issue",
    );
    await click(user, "Retry session");
    expect(
      await screen.findByRole("heading", { name: "Protect your account" }),
    ).toBeVisible();
    expect(
      vi.mocked(request).mock.calls.filter(([path]) => path === "setup"),
    ).toHaveLength(1);
  });

  it.each([true, false])(
    "enrolls in 2FA and applies the enforcement toggle (%s)",
    async (enforce) => {
      const user = start();
      await create(user);
      await click(user, "Enable 2FA");
      if (enforce)
        await user.click(
          screen.getByLabelText("Require 2FA for all users on this instance"),
        );
      field("Current password", "demo-password");
      await click(user, "Continue");
      field("Authenticator code", "012345");
      await click(user, "Enable and continue");
      expect(
        await screen.findByRole("heading", {
          name: "Make Startship reachable",
        }),
      ).toBeVisible();
      expect(request).toHaveBeenCalledWith("totp/confirm", { code: "012345" });
      if (enforce) {
        expect(request).toHaveBeenCalledWith("system/policies");
        expect(request).toHaveBeenCalledWith(
          "system/policies",
          { security: { require_totp: true } },
          "PUT",
        );
      } else expect(request).not.toHaveBeenCalledWith("system/policies");
    },
  );

  it("uses the verified network detection and applies the selected VPN and webhook URL", async () => {
    const user = start();
    await create(user);
    await click(user, "Skip for now");
    expect(screen.getByText("Tailscale")).toBeVisible();
    expect(
      screen.getByText("Cloudflare Tunnel", { selector: "strong" }),
    ).toBeVisible();
    expect(screen.getByText("Recommended: VPN interface.")).toBeVisible();
    expect(screen.getByLabelText("Public Webhook URL (optional)")).toHaveValue(
      "https://hooks.example.com",
    );
    const exposure = screen.getByLabelText("Dashboard exposure");
    expect(exposure).toHaveClass("field-lg");
    await user.selectOptions(exposure, "vpn");
    expect(screen.getByLabelText("VPN interface")).toHaveClass("field-lg");
    await click(user, "Apply network settings");
    expect(request).toHaveBeenCalledWith(
      "system/dashboard",
      {
        dashboard_listen: ["tailscale0:9100", "127.0.0.1:9100"],
        dashboard_domain: "",
        trusted_proxies: [],
        public_url: "https://hooks.example.com",
      },
      "PUT",
    );
    expect(
      await screen.findByRole("heading", { name: "Connect a GitHub App" }),
    ).toBeVisible();
  });

  it("previews the selected VPN address with a copyable SSH fallback before saving", async () => {
    const user = start();
    await create(user);
    await click(user, "Skip for now");
    const exposure = screen.getByLabelText("Dashboard exposure");
    const title = "Reconnecting after you apply";
    expect(screen.queryByRole("heading", { name: title })).toBeNull();
    await user.selectOptions(exposure, "vpn");
    const instructions = [
      "From a device on the VPN, open http://100.64.1.2:9100",
      "",
      "SSH fallback: ssh -L 9100:127.0.0.1:9100 USER@THIS_SERVER",
      "Then open http://localhost:9100",
    ].join("\n");
    expect(
      await screen.findByText(/This tab uses the local address/),
    ).toBeVisible();
    await click(user, "Copy instructions");
    expect(await navigator.clipboard.readText()).toBe(instructions);
    expect(screen.getByText("Copied.")).toBeVisible();
    expect(screen.getByText("Copied.").parentElement).toHaveClass(
      "copy-action",
    );
    expect(request).not.toHaveBeenCalledWith(
      "system/dashboard",
      expect.anything(),
      "PUT",
    );
  });

  it("selects the loopback instructions when copying is unavailable", async () => {
    const user = start();
    await create(user);
    await click(user, "Skip for now");
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValueOnce(
      new Error("insecure context"),
    );
    await user.selectOptions(
      screen.getByLabelText("Dashboard exposure"),
      "loopback",
    );
    await screen.findByText(/Only clients on this server/);
    await click(user, "Copy instructions");
    expect(window.getSelection()?.toString()).toBe(
      "ssh -L 9100:127.0.0.1:9100 USER@THIS_SERVER\nThen open http://localhost:9100",
    );
    expect(screen.getByText(/The text is selected/)).toBeVisible();
    await user.selectOptions(
      screen.getByLabelText("Dashboard exposure"),
      "proxy",
    );
    expect(
      screen.queryByRole("button", { name: "Copy instructions" }),
    ).toBeNull();
  });

  it("refreshes detection when unavailable and applies router and ACME settings for an HTTPS domain", async () => {
    state.tokenRequired = false;
    const user = start();
    await create(user);
    await click(user, "Skip for now");
    expect(await screen.findByText("Tailscale")).toBeVisible();
    expect(request).toHaveBeenCalledWith("system/network-detect?mode=solo");
    await user.selectOptions(
      screen.getByLabelText("Dashboard exposure"),
      "domain",
    );
    field("HTTPS admin domain", "localhost");
    await click(user, "Apply network settings");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Enter a hostname",
    );
    expect(request).not.toHaveBeenCalledWith("system/router");
    field("HTTPS admin domain", "admin.example.com");
    field("ACME email (optional)", "admin@example.com");
    await click(user, "Apply network settings");
    expect(request).toHaveBeenCalledWith(
      "system/router",
      { enabled: true, http_listen: [":80"], https_listen: [":443"] },
      "PUT",
    );
    expect(request).toHaveBeenCalledWith(
      "system/acme",
      { email: "admin@example.com", directory_url: "https://acme.example.com" },
      "PUT",
    );
    expect(request).toHaveBeenCalledWith(
      "system/dashboard",
      expect.objectContaining({ dashboard_domain: "admin.example.com" }),
      "PUT",
    );
    expect(
      await screen.findByRole("link", { name: "https://admin.example.com" }),
    ).toBeVisible();
  });

  it("skips network configuration, sends the GitHub manifest for the personal workspace, and finishes", async () => {
    const submit = vi
      .spyOn(HTMLFormElement.prototype, "submit")
      .mockImplementation(() => {});
    try {
      const user = start();
      await create(user);
      await click(user, "Skip for now");
      await click(user, "Skip and keep current settings");
      expect(request).not.toHaveBeenCalledWith(
        "system/dashboard",
        expect.anything(),
        "PUT",
      );
      expect(
        screen.getByLabelText("GitHub organization (optional)"),
      ).toHaveValue("");
      field("GitHub organization (optional)", "engineering");
      await click(user, "Create GitHub App");
      expect(request).toHaveBeenCalledWith("system/github-app/manifest", {
        workspace_id: "personal",
        organization: "engineering",
      });
      expect(submit).toHaveBeenCalledOnce();
      await click(user, "Finish setup");
      expect(screen.getByText("/workspace/personal")).toBeVisible();
      expect(state.completeOnboarding).toHaveBeenCalledOnce();
    } finally {
      submit.mockRestore();
    }
  });
});
