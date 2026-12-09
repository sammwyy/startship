import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ProjectIcon } from "./ProjectIcon";

describe("ProjectIcon", () => {
  it("shows a custom symbol when set", () => {
    render(
      <ProjectIcon
        project={{
          id: "app",
          project_icon: { type: "symbol", symbol: "🚀", revision: "one" },
        }}
      />,
    );
    expect(screen.getByText("🚀")).toBeInTheDocument();
  });

  it("falls back on a missing favicon and retries after a new deployment", () => {
    const project = {
      id: "app",
      project_icon: { type: "favicon" as const, revision: "one" },
      active_deployment: "release-one",
    };
    const { container, rerender } = render(<ProjectIcon project={project} />);
    const image = screen.getByAltText("");
    expect(image.getAttribute("src")).toContain("/api/projects/app/icon?");
    fireEvent.error(image);
    expect(screen.queryByAltText("")).not.toBeInTheDocument();
    expect(container.querySelector("svg")).toBeInTheDocument();
    rerender(
      <ProjectIcon
        project={{ ...project, active_deployment: "release-two" }}
      />,
    );
    expect(screen.getByAltText("").getAttribute("src")).toContain(
      "release-two",
    );
  });
});
