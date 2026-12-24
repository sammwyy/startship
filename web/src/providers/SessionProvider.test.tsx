import { useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { request } from "../services/api";
import { SessionProvider, useSession } from "./SessionProvider";

vi.mock("../services/api", async (original) => ({
  ...(await original<typeof import("../services/api")>()),
  request: vi.fn(),
}));
let reads = 0;
let failRefresh = false;
const lostAccess = vi.fn();
function Probe() {
  const session = useSession();
  const [done, setDone] = useState(false);
  if (
    session.user &&
    (!session.user.platform_admin || !session.can("users.manage"))
  )
    lostAccess();
  return (
    <>
      <span>{session.user?.username}</span>
      {session.setupRequired && <span>Setup required</span>}
      {session.tokenRequired && <span>Code required</span>}
      {session.onboardingActive && <span>Onboarding active</span>}
      {!session.user && !session.loading && <span>Signed out</span>}
      {session.can("users.manage") && <span>Admin controls</span>}
      {session.user?.must_change_password && <span>Rotation required</span>}
      <button
        onClick={() =>
          void session
            .updateAccount({
              current_password: "temporary",
              new_password: "replacement",
              username: "renamed",
            })
            .then(() => setDone(true))
        }
      >
        Save account
      </button>
      <button onClick={() => void session.logout()}>Sign out</button>
      <button
        onClick={() => {
          session.startOnboarding();
          void session.refreshSession();
        }}
      >
        Connect setup session
      </button>
      <button onClick={session.completeOnboarding}>Finish onboarding</button>
      <button onClick={() => void session.login("admin", "password123")}>
        Sign in
      </button>
      {done && <span>Saved</span>}
    </>
  );
}
beforeEach(() => {
  reads = 0;
  failRefresh = false;
  vi.mocked(request).mockImplementation(async (path, body) => {
    if (path === "setup") return { required: false };
    if (body) return { id: "admin", username: "renamed" };
    reads++;
    if (reads > 1 && failRefresh)
      throw new Error("Daemon temporarily unavailable");
    return {
      id: "admin",
      username: reads > 1 ? "renamed" : "admin",
      permissions: ["users.manage"],
      platform_admin: true,
      must_change_password: reads === 1,
    };
  });
});
describe("account session updates", () => {
  it("exposes setup token requirements and keeps onboarding active after loading the new account", async () => {
    vi.mocked(request).mockImplementation(async (path) => {
      if (path === "setup")
        return { required: true, completed: false, token_required: true };
      if (path === "me")
        return { id: "admin", username: "new-admin", platform_admin: true };
      throw new Error(`Unexpected request: ${path}`);
    });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <SessionProvider>
          <Probe />
        </SessionProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Code required")).toBeVisible();
    expect(screen.getByText("Setup required")).toBeVisible();
    expect(request).not.toHaveBeenCalledWith("me");
    await userEvent.click(
      screen.getByRole("button", { name: "Connect setup session" }),
    );
    expect(await screen.findByText("new-admin")).toBeVisible();
    expect(screen.queryByText("Setup required")).not.toBeInTheDocument();
    expect(screen.queryByText("Code required")).not.toBeInTheDocument();
    expect(screen.getByText("Onboarding active")).toBeVisible();
    await userEvent.click(
      screen.getByRole("button", { name: "Finish onboarding" }),
    );
    expect(screen.queryByText("Onboarding active")).not.toBeInTheDocument();
  });
  it("updates active session observers on logout and login, without retaining private cached resources", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, gcTime: 0 } },
    });
    render(
      <QueryClientProvider client={client}>
        <SessionProvider>
          <Probe />
        </SessionProvider>
      </QueryClientProvider>,
    );
    await screen.findByText("Admin controls");
    client.setQueryData(["projects"], ["private project"]);
    await userEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await screen.findByText("Signed out");
    expect(screen.queryByText("Admin controls")).not.toBeInTheDocument();
    expect(client.getQueryData(["projects"])).toBeUndefined();
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByText("Admin controls")).toBeInTheDocument();
    expect(screen.queryByText("Signed out")).not.toBeInTheDocument();
  });
  it("transitions expired sessions back to login and permits signing in again", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, gcTime: 0 } },
    });
    render(
      <QueryClientProvider client={client}>
        <SessionProvider>
          <Probe />
        </SessionProvider>
      </QueryClientProvider>,
    );
    await screen.findByText("Admin controls");
    await act(async () => {
      window.dispatchEvent(new Event("session-expired"));
    });
    expect(await screen.findByText("Signed out")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByText("Admin controls")).toBeInTheDocument();
  });
  it.each([false, true])(
    "preserves privileges after PATCH /me, including when refresh fails: %s",
    async (unavailable) => {
      failRefresh = unavailable;
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: 0 } },
      });
      render(
        <QueryClientProvider client={client}>
          <SessionProvider>
            <Probe />
          </SessionProvider>
        </QueryClientProvider>,
      );
      await screen.findByText("Admin controls");
      expect(screen.getByText("Rotation required")).toBeInTheDocument();
      await userEvent.click(screen.getByText("Save account"));
      await screen.findByText("Saved");
      expect(screen.getByText("renamed")).toBeInTheDocument();
      expect(screen.getByText("Admin controls")).toBeInTheDocument();
      expect(screen.queryByText("Rotation required")).not.toBeInTheDocument();
      expect(lostAccess).not.toHaveBeenCalled();
      expect(reads).toBe(2);
    },
  );
});
