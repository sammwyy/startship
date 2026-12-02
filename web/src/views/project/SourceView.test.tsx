import { fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { Project } from "../../services/types";
import { SourceView } from "./SourceView";

const state = vi.hoisted(() => ({
  project: {} as Project,
}));
vi.mock("../../layouts/ProjectLayout", () => ({
  useProject: () => ({ project: state.project }),
}));
vi.mock("../../providers/SessionProvider", () => ({
  useSession: () => ({ can: () => true }),
}));
vi.mock("../../providers/UIProvider", () => ({
  useUI: () => ({}),
}));
vi.mock("../../components/ProjectHeading", () => ({
  ProjectHeading: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

const project = {
  id: "project-1",
  name: "Example",
  workspace_id: "workspace-1",
  webhook_secret: "fixture-secret",
};

it("shows the payload URL and revealable secret for a manual source", () => {
  state.project = project;
  render(<SourceView />);

  expect(screen.getByLabelText("Payload URL")).toHaveValue(
    `${location.origin}/api/webhooks/github/project-1`,
  );
  expect(screen.getByLabelText("Webhook secret")).toHaveAttribute(
    "type",
    "password",
  );
  fireEvent.click(screen.getByRole("button", { name: "Show secret" }));
  expect(screen.getByLabelText("Webhook secret")).toHaveAttribute(
    "type",
    "text",
  );
});

it("hides manual webhook controls for a GitHub App source even if it has a secret", () => {
  state.project = {
    ...project,
    github: {
      installation_id: 1,
      repository_id: 2,
      repository: "org/example",
    },
  };
  render(<SourceView />);

  expect(
    screen.getByText(/delivers signed events automatically/),
  ).toBeVisible();
  expect(screen.queryByLabelText("Payload URL")).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Webhook secret")).not.toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "Show secret" }),
  ).not.toBeInTheDocument();
});
