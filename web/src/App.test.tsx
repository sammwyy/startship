import { render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { App } from "./App";

const { loadDashboard } = vi.hoisted(() => ({
  loadDashboard: vi.fn(() => ({ default: () => <p>Dashboard</p> })),
}));
vi.mock("./Dashboard", loadDashboard);
vi.mock("./views/PublicStatusView", () => ({
  PublicStatusView: ({ slug }: { slug: string }) => <p>Status: {slug}</p>,
}));

it("loads public status without initializing the dashboard", async () => {
  const { rerender } = render(<App pathname="/status/TEAM-STATUS" />);
  expect(await screen.findByText("Status: TEAM-STATUS")).toBeInTheDocument();
  expect(loadDashboard).not.toHaveBeenCalled();

  rerender(<App pathname="/" />);
  expect(await screen.findByText("Dashboard")).toBeInTheDocument();
  expect(loadDashboard).toHaveBeenCalledOnce();
});
