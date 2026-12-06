import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { MaintenanceCard } from "./MaintenanceCard";
import type { DeploymentEnvironment } from "../../services/types";

const requestMock = vi.hoisted(() => vi.fn());
vi.mock("../../services/api", () => ({ request: requestMock }));

function sampleEnv(
  overrides?: Partial<DeploymentEnvironment>,
): DeploymentEnvironment {
  return {
    id: "env-prod",
    kind: "persistent",
    name: "Production",
    production: true,
    traffic_view: true,
    ref_kind: "default",
    auto_deploy: true,
    state: "enabled",
    version: 3,
    limits: {},
    maintenance: {
      enabled: false,
      headline: "",
      message: "",
      retry_after_seconds: 0,
      eta: "",
      bypass_cidrs: [],
      bypass_token: "",
      bypass_token_configured: false,
    },
    ...overrides,
  };
}

it("updates live 503 preview and submits maintenance settings", async () => {
  requestMock.mockResolvedValue({});
  const onSave = vi.fn().mockResolvedValue(undefined);
  render(
    <MaintenanceCard
      path="projects/proj-1/environments/env-prod"
      environment={sampleEnv()}
      host="app.example.com"
      editable={true}
      onSave={onSave}
    />,
  );

  fireEvent.change(screen.getByLabelText("Headline"), {
    target: { value: "Database migration" },
  });
  fireEvent.change(screen.getByLabelText("Message"), {
    target: { value: "Upgrading storage cluster." },
  });
  fireEvent.change(screen.getByLabelText("Retry-After (seconds)"), {
    target: { value: "600" },
  });
  fireEvent.change(screen.getByLabelText("Estimated return (optional)"), {
    target: { value: "10 minutes" },
  });
  fireEvent.change(screen.getByLabelText("Allowlisted IPs or CIDRs"), {
    target: { value: "203.0.113.5, 10.0.0.0/24" },
  });
  fireEvent.change(screen.getByLabelText("Bypass token"), {
    target: { value: "ops-secret" },
  });

  // Live preview reflects changes immediately without saving.
  expect(
    screen.getByRole("heading", { name: "Database migration" }),
  ).toBeInTheDocument();
  expect(
    screen.getByText("Upgrading storage cluster.", { selector: "p" }),
  ).toBeInTheDocument();
  expect(screen.getAllByText("10 minutes")).toHaveLength(2);
  expect(screen.getByText("app.example.com")).toBeInTheDocument();

  // Switch preview theme to light.
  fireEvent.click(screen.getByRole("button", { name: "Light" }));
  expect(screen.getByRole("button", { name: "Light" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );

  fireEvent.click(screen.getByLabelText("Pause scheduled jobs"));
  fireEvent.click(screen.getByLabelText("Stop deployment containers"));

  // Quick Turn on button sends PUT with enabled=true.
  fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
  await waitFor(() =>
    expect(requestMock).toHaveBeenCalledWith(
      "projects/proj-1/environments/env-prod/maintenance",
      {
        version: 3,
        enabled: true,
        headline: "Database migration",
        message: "Upgrading storage cluster.",
        retry_after_seconds: 600,
        eta: "10 minutes",
        bypass_cidrs: ["203.0.113.5", "10.0.0.0/24"],
        bypass_token: "ops-secret",
        pause_cron: true,
        stop_containers: true,
      },
      "PUT",
    ),
  );
  expect(onSave).toHaveBeenCalled();
});

it("disables cron pausing outside Production and surfaces runtime errors", async () => {
  requestMock.mockReset();
  requestMock.mockResolvedValue({ runtime_error: "stop web-1: exit 1" });
  const onSave = vi.fn().mockResolvedValue(undefined);
  render(
    <MaintenanceCard
      path="projects/proj-1/environments/env-stage"
      environment={sampleEnv({
        id: "env-stage",
        name: "Staging",
        production: false,
      })}
      editable={true}
      onSave={onSave}
    />,
  );
  expect(screen.getByLabelText("Pause scheduled jobs")).toBeDisabled();
  fireEvent.click(screen.getByLabelText("Stop deployment containers"));
  fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
  await waitFor(() =>
    expect(requestMock).toHaveBeenCalledWith(
      "projects/proj-1/environments/env-stage/maintenance",
      expect.objectContaining({
        enabled: true,
        pause_cron: false,
        stop_containers: true,
      }),
      "PUT",
    ),
  );
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "stop web-1: exit 1",
  );
});
