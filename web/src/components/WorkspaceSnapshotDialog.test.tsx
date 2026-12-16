import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  buildSanitizedSnapshot,
  renderWorkspaceSnapshotPng,
} from "../lib/workspaceSnapshot";
import { WorkspaceSnapshotButton } from "./WorkspaceSnapshotDialog";

vi.mock("../lib/workspaceSnapshot", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/workspaceSnapshot")>()),
  renderWorkspaceSnapshotPng: vi.fn(),
}));

const makeSnapshot = (theme: "dark" | "light") =>
  buildSanitizedSnapshot({
    projects: [],
    containers: [],
    releases: [],
    routesByProject: new Map(),
    theme,
  });

const create = vi.fn();
const revoke = vi.fn();
const showModal = HTMLDialogElement.prototype.showModal;
beforeEach(() => {
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  vi.stubGlobal(
    "URL",
    Object.assign(class extends URL {}, {
      createObjectURL: create,
      revokeObjectURL: revoke,
    }),
  );
});
afterEach(() => {
  HTMLDialogElement.prototype.showModal = showModal;
  delete document.documentElement.dataset.theme;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.resetAllMocks();
});

it("captures only on opt-in, previews the actual PNG in either theme, and downloads the selected preview", async () => {
  document.documentElement.dataset.theme = "light";
  const capture = vi.fn(makeSnapshot);
  const light = new Blob(["light"], { type: "image/png" });
  const dark = new Blob(["dark"], { type: "image/png" });
  vi.mocked(renderWorkspaceSnapshotPng)
    .mockResolvedValueOnce(light)
    .mockResolvedValueOnce(dark);
  create.mockReturnValueOnce("blob:light").mockReturnValueOnce("blob:dark");
  const click = vi
    .spyOn(HTMLAnchorElement.prototype, "click")
    .mockImplementation(() => {});

  render(<WorkspaceSnapshotButton capture={capture} />);
  expect(capture).not.toHaveBeenCalled();
  expect(renderWorkspaceSnapshotPng).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Share snapshot" }));
  expect(
    screen.getByRole("dialog", { name: "Private workspace snapshot" }),
  ).toBeVisible();
  expect(screen.getByText(/Generated locally in your browser/)).toBeVisible();
  expect(capture).toHaveBeenCalledExactlyOnceWith("light");
  expect(screen.getByRole("button", { name: "Light" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  const lightImage = await screen.findByRole("img", {
    name: "Light workspace snapshot preview",
  });
  expect(lightImage).toHaveAttribute("src", "blob:light");
  expect(create).toHaveBeenCalledWith(light);
  const zoom = screen.getByRole("button", { name: "Zoom" });
  fireEvent.click(zoom);
  expect(zoom).toHaveAttribute("aria-pressed", "true");
  expect(screen.getByRole("region", { name: "Snapshot preview" })).toHaveClass(
    "snapshot-preview-zoomed",
  );
  fireEvent.click(zoom);
  expect(zoom).toHaveAttribute("aria-pressed", "false");

  fireEvent.click(screen.getByRole("button", { name: "Dark" }));
  expect(screen.getByRole("button", { name: "Download PNG" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "Zoom" })).toBeDisabled();
  const darkImage = await screen.findByRole("img", {
    name: "Dark workspace snapshot preview",
  });
  expect(darkImage).toHaveAttribute("src", "blob:dark");
  expect(create).toHaveBeenCalledWith(dark);
  expect(revoke).toHaveBeenCalledWith("blob:light");
  expect(capture).toHaveBeenCalledTimes(1);
  expect(document.documentElement.dataset.theme).toBe("light");

  fireEvent.click(screen.getByRole("button", { name: "Download PNG" }));
  expect(click).toHaveBeenCalledTimes(1);
  expect(click.mock.contexts[0]).toMatchObject({
    href: "blob:dark",
    download: "startship-workspace-snapshot-dark.png",
  });
  fireEvent.click(screen.getByRole("button", { name: "Close" }));
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  expect(revoke).toHaveBeenCalledWith("blob:dark");
});

it("does not offer a download when PNG encoding fails", async () => {
  vi.mocked(renderWorkspaceSnapshotPng).mockRejectedValue(
    new Error("Canvas unavailable"),
  );
  render(<WorkspaceSnapshotButton capture={makeSnapshot} />);
  fireEvent.click(screen.getByRole("button", { name: "Share snapshot" }));
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "Could not generate the snapshot in this browser.",
  );
  expect(screen.queryByRole("img")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Download PNG" })).toBeDisabled();
  expect(create).not.toHaveBeenCalled();
});
