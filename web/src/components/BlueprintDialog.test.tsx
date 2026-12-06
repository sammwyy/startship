import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { request, requestText } from "../services/api";
import { BlueprintButton } from "./BlueprintDialog";

vi.mock("../services/api", () => ({
  request: vi.fn(),
  requestText: vi.fn(),
}));

const yaml = "apiVersion: startship.io/v1alpha1\nkind: StackBlueprint\n";
const showModal = HTMLDialogElement.prototype.showModal;

beforeEach(() => {
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  vi.mocked(requestText).mockResolvedValue(yaml);
});

afterEach(() => {
  HTMLDialogElement.prototype.showModal = showModal;
  vi.clearAllMocks();
});

it("loads the project export and copies the redacted YAML", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });
  try {
    render(
      <BlueprintButton
        kind="projects"
        id="project-id"
        workspaceId="workspace-id"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Blueprint" }));
    await screen.findByText(/apiVersion: startship.io/);
    expect(requestText).toHaveBeenCalledWith(
      "projects/project-id/blueprint",
      expect.any(AbortSignal),
    );
    fireEvent.click(screen.getByRole("button", { name: "Copy YAML" }));
    await screen.findByText("Copied to clipboard.");
    expect(writeText).toHaveBeenCalledWith(yaml);
  } finally {
    if (clipboard) Object.defineProperty(navigator, "clipboard", clipboard);
    else Reflect.deleteProperty(navigator, "clipboard");
  }
});

it("requires a dry run and secret values before importing into the workspace", async () => {
  const preview = {
    changes: [{ kind: "project", name: "copy-API", action: "create" }],
    required_secrets: ["project.env.API_KEY"],
    can_apply: false,
  };
  vi.mocked(request)
    .mockResolvedValueOnce(preview)
    .mockResolvedValue({ ...preview, can_apply: true });
  render(
    <BlueprintButton
      kind="workspaces"
      id="workspace-id"
      workspaceId="workspace-id"
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Blueprint" }));
  await screen.findByText(/apiVersion: startship.io/);
  fireEvent.click(screen.getByRole("button", { name: "Import" }));
  fireEvent.change(screen.getByLabelText("Blueprint YAML"), {
    target: { value: yaml },
  });
  fireEvent.change(screen.getByLabelText("Name prefix"), {
    target: { value: "copy-" },
  });
  const apply = screen.getByRole("button", { name: "Apply blueprint" });
  expect(apply).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
  await screen.findByText("copy-API");
  expect(apply).toBeDisabled();
  const secret = screen.getByLabelText("project.env.API_KEY");
  expect(secret).toHaveAttribute("type", "password");
  fireEvent.change(secret, { target: { value: "fixture-value" } });
  fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
  const checkedSecret = await screen.findByLabelText("project.env.API_KEY");
  fireEvent.change(checkedSecret, { target: { value: "" } });
  expect(apply).toBeDisabled();
  fireEvent.change(checkedSecret, { target: { value: "fixture-value" } });
  fireEvent.click(apply);
  await screen.findByText("Blueprint applied. No workloads were started.");
  await waitFor(() =>
    expect(request).toHaveBeenLastCalledWith(
      "workspaces/workspace-id/blueprint/apply",
      {
        yaml,
        prefix: "copy-",
        conflict: "fail",
        secrets: { "project.env.API_KEY": "fixture-value" },
      },
    ),
  );
  expect(screen.getByText("Import result")).toBeInTheDocument();

  vi.mocked(request).mockResolvedValueOnce({
    ...preview,
    changes: [{ kind: "project", name: "copy-API", action: "conflict" }],
  });
  fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
  expect(await screen.findByText("Dry-run preview")).toBeInTheDocument();
  expect(screen.getByText("conflict")).toBeInTheDocument();
  expect(screen.getByLabelText("project.env.API_KEY")).toHaveValue("");
  expect(screen.queryByText("Import result")).not.toBeInTheDocument();
  expect(screen.getByRole("status")).toHaveTextContent(
    "Resources are created in this workspace.",
  );
});

it("previews sync updates and reports a no-op sync", async () => {
  vi.mocked(request)
    .mockResolvedValueOnce({
      changes: [
        { kind: "project", name: "Stable", action: "unchanged" },
        { kind: "project", name: "API", action: "update" },
        { kind: "project", name: "New", action: "create" },
      ],
      required_secrets: [],
      can_apply: true,
    })
    .mockResolvedValueOnce({
      changes: [{ kind: "project", name: "API", action: "unchanged" }],
      required_secrets: [],
      can_apply: true,
    });
  render(
    <BlueprintButton
      kind="workspaces"
      id="workspace-id"
      workspaceId="workspace-id"
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Blueprint" }));
  await screen.findByText(/apiVersion: startship.io/);
  fireEvent.click(screen.getByRole("button", { name: "Import" }));
  fireEvent.click(screen.getByRole("button", { name: "Mode" }));
  fireEvent.click(
    screen.getByRole("option", { name: "Sync existing resources" }),
  );
  expect(screen.queryByRole("button", { name: "Name conflicts" })).toBeNull();
  fireEvent.change(screen.getByLabelText("Blueprint YAML"), {
    target: { value: yaml },
  });
  const sync = screen.getByRole("button", { name: "Sync blueprint" });
  expect(sync).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
  await screen.findByText("update");
  expect(
    screen
      .getAllByRole("row")
      .slice(1)
      .map((row) => row.textContent),
  ).toEqual(["updateprojectAPI", "createprojectNew", "unchangedprojectStable"]);
  expect(sync).toBeEnabled();
  fireEvent.click(sync);
  await screen.findByText("Sync result");
  expect(screen.getByText("0 changes")).toBeInTheDocument();
  expect(screen.getByText("unchanged")).toBeInTheDocument();
  expect(vi.mocked(request).mock.calls).toEqual(
    ["validate", "apply"].map((action) => [
      `workspaces/workspace-id/blueprint/${action}`,
      { yaml, prefix: "", mode: "sync", secrets: {} },
    ]),
  );
});
