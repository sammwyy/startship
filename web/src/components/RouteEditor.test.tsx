import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import { RouteEditor } from "./RouteEditor";
import { request } from "../services/api";
import type {
  Container,
  Certificate,
  DomainRoute,
  WorkspaceDomain,
} from "../services/types";

vi.mock("../services/api", () => ({ request: vi.fn() }));

const web: Container = {
  id: "web",
  name: "website",
  project_id: "p",
  port: 3000,
};
const api: Container = {
  id: "api",
  name: "backend",
  project_id: "p",
  port: 8080,
};
const domain: WorkspaceDomain = {
  id: "d",
  name: "example.com",
  apex: true,
  subdomains: true,
  routes: 0,
};
const route: DomainRoute = {
  id: "r",
  host: "api.example.com",
  path_prefix: "/api",
  container_id: "api",
  port: 9000,
  strip_prefix: true,
};

function setup(
  options: {
    containers?: Container[];
    domains?: WorkspaceDomain[];
    route?: DomainRoute;
    admin?: boolean;
    certificates?: Certificate[];
    certificatesAvailable?: boolean;
    workspaceId?: string;
    onSave?: () => Promise<void>;
  } = {},
) {
  const onSave = options.onSave || vi.fn().mockResolvedValue(undefined);
  render(
    <MemoryRouter>
      <RouteEditor
        containers={[web]}
        domains={[domain]}
        workspaceId="w"
        onCancel={vi.fn()}
        {...options}
        onSave={onSave}
      />
    </MemoryRouter>,
  );
  return { user: userEvent.setup(), onSave };
}

describe("domain routing editor", () => {
  it("selects only covering certificates, previews HTTPS and saves the explicit binding and redirect", async () => {
    const certificate: Certificate = {
      id: "cert",
      workspace_id: "w",
      domains: ["example.com"],
      source: "upload",
      issuer: "Test issuer",
      not_before: "2020-01-01T00:00:00Z",
      not_after: "2099-01-01T00:00:00Z",
      status: "active",
      auto_renew: false,
      cert_pem: "PEM",
    };
    const { user, onSave } = setup({
      certificates: [
        certificate,
        { ...certificate, id: "other", domains: ["other.test"] },
      ],
    });
    await user.type(screen.getByLabelText("Hostname"), "example.com");
    await user.click(screen.getByText("HTTPS and certificates"));
    expect(screen.getByText("https://")).toBeInTheDocument();
    expect(
      screen.queryByRole("option", { name: /other.test/ }),
    ).not.toBeInTheDocument();
    await user.click(
      screen.getByRole("option", { name: /example.com.*Uploaded/ }),
    );
    await user.click(screen.getByLabelText("Force HTTPS"));
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ certificate_id: "cert", force_https: true }),
    );
  });
  it("uploads a certificate inline, updates HTTPS preview, and saves the new certificate", async () => {
    vi.mocked(request).mockResolvedValueOnce({
      id: "uploaded-cert",
      workspace_id: "w",
      domains: ["example.com"],
      source: "upload",
      issuer: "Test issuer",
      not_before: "2020-01-01T00:00:00Z",
      not_after: "2099-01-01T00:00:00Z",
      status: "active",
      auto_renew: false,
      cert_pem: "CERT",
    } satisfies Certificate);
    const { user, onSave } = setup();
    await user.type(screen.getByLabelText("Hostname"), "example.com");
    await user.click(screen.getByText("HTTPS and certificates"));
    expect(screen.getByText("http://")).toBeInTheDocument();
    await user.click(
      screen.getByRole("option", { name: /Upload certificate/ }),
    );
    await user.type(
      screen.getByLabelText("Certificate chain PEM"),
      "-----BEGIN CERTIFICATE-----",
    );
    await user.type(
      screen.getByLabelText("Private key PEM"),
      "-----BEGIN PRIVATE KEY-----",
    );
    await user.click(
      screen.getByRole("button", { name: "Upload certificate" }),
    );
    expect(screen.getByText("https://")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ certificate_id: "uploaded-cert" }),
    );
  });
  it("preserves inaccessible certificate bindings without offering selection", () => {
    setup({
      route: { ...route, certificate_id: "hidden" },
      certificatesAvailable: false,
    });
    expect(screen.getByRole("button", { name: "Certificate" })).toBeDisabled();
    expect(document.querySelector('[name="certificate_id"]')).toHaveValue(
      "hidden",
    );
  });
  it("lets contributors retain an existing external host without a misleading preview", async () => {
    const { user, onSave } = setup({
      route: { ...route, container_id: "web", host: "legacy.test", port: 0 },
    });
    expect(screen.getByLabelText("Hostname")).toHaveValue("legacy.test");
    expect(
      screen.getByText(/outside the workspace’s registered domains/),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Hostname")).toBeEnabled();
    await user.clear(screen.getByLabelText("Path"));
    await user.type(screen.getByLabelText("Path"), "/status");
    expect(screen.getByText("legacy.test/status")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save route" }));
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ host: "legacy.test", path_prefix: "/status" }),
    );
    await user.clear(screen.getByLabelText("Hostname"));
    await user.type(screen.getByLabelText("Hostname"), "example.com");
    expect(
      screen.queryByText(/outside the workspace’s registered domains/),
    ).not.toBeInTheDocument();
  });
  it("allows retaining an existing host with no registered workspace domains", async () => {
    const { user, onSave } = setup({
      domains: [],
      route: { ...route, container_id: "web", host: "legacy.test" },
    });
    expect(screen.getByLabelText("Hostname")).toHaveValue("legacy.test");
    await user.click(screen.getByRole("button", { name: "Save route" }));
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ host: "legacy.test" }),
    );
  });
  it("automatically targets a single container and follows its detected port", async () => {
    const { user, onSave } = setup();
    expect(
      screen.queryByRole("button", { name: "Container" }),
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText("Container port")).toHaveValue(3000);
    expect(screen.getByLabelText("Hostname")).toHaveFocus();
    expect(
      screen.getByText("Path and port settings").closest("details"),
    ).not.toHaveAttribute("open");
    expect(
      screen.getByText("HTTPS and certificates").closest("details"),
    ).not.toHaveAttribute("open");
    await user.type(
      screen.getByLabelText("Hostname"),
      " https://EXAMPLE.com/ ",
    );
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    expect(onSave).toHaveBeenCalledWith({
      host: "example.com",
      container_id: "web",
      path_prefix: "/",
      port: 0,
      strip_prefix: false,
      certificate_id: "",
      force_https: false,
    });
  });
  it("updates the destination port when choosing a container and saves a custom port and wildcard path", async () => {
    const { user, onSave } = setup({ containers: [web, api] });
    await user.type(screen.getByLabelText("Hostname"), "service.example.com");
    await user.click(screen.getByRole("button", { name: "Container" }));
    await user.click(screen.getByRole("option", { name: "backend" }));
    await user.click(screen.getByText("Path and port settings"));
    expect(screen.getByLabelText("Container port")).toHaveValue(8080);
    await user.clear(screen.getByLabelText("Container port"));
    await user.type(screen.getByLabelText("Container port"), "9000");
    await user.clear(screen.getByLabelText("Path"));
    await user.type(screen.getByLabelText("Path"), "api");
    await user.click(
      screen.getByLabelText("Remove the path prefix before forwarding"),
    );
    expect(screen.getByText("service.example.com/api")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    expect(onSave).toHaveBeenCalledWith({
      host: "service.example.com",
      container_id: "api",
      path_prefix: "/api",
      port: 9000,
      strip_prefix: true,
      certificate_id: "",
      force_https: false,
    });
  });
  it("preserves the target, host, port and path behavior when editing", async () => {
    const { user, onSave } = setup({ containers: [web, api], route });
    expect(screen.getByRole("button", { name: "Container" })).toHaveTextContent(
      "backend",
    );
    expect(screen.getByLabelText("Hostname")).toHaveValue("api.example.com");
    expect(screen.getByLabelText("Container port")).toHaveValue(9000);
    expect(
      screen.getByLabelText("Remove the path prefix before forwarding"),
    ).toBeChecked();
    await user.click(screen.getByRole("button", { name: "Save route" }));
    expect(onSave).toHaveBeenCalledWith({
      host: route.host,
      container_id: "api",
      path_prefix: "/api",
      port: 9000,
      strip_prefix: true,
      certificate_id: "",
      force_https: false,
    });
  });
  it("requires a registered domain for ordinary users but allows a custom host for Platform Admins", async () => {
    const first = render(
      <RouteEditor
        containers={[web]}
        domains={[]}
        onSave={vi.fn()}
        onCancel={vi.fn()}
      />,
    );
    expect(
      screen.getByRole("button", { name: "Connect domain" }),
    ).toBeDisabled();
    first.unmount();
    const { user, onSave } = setup({ domains: [], admin: true });
    await user.type(screen.getByLabelText("Hostname"), "custom.test");
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ host: "custom.test" }),
    );
  });
  it("keeps entered values and shows a failed save without closing the editor", async () => {
    const { user } = setup({
      onSave: vi.fn().mockRejectedValue(new Error("route already exists")),
    });
    await user.type(screen.getByLabelText("Hostname"), "example.com");
    await user.click(screen.getByRole("button", { name: "Connect domain" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "route already exists",
    );
    expect(screen.getByLabelText("Container port")).toHaveValue(3000);
    await user.type(screen.getByLabelText("Hostname"), "a");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});
