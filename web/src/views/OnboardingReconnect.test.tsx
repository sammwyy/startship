import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { request } from "../services/api";
import { OnboardingReconnect } from "./OnboardingReconnect";

vi.mock("../services/api", async (original) => ({
  ...(await original<typeof import("../services/api")>()),
  request: vi.fn(),
}));

function preview(url: string, addresses = ["100.64.1.2"]) {
  const location = new URL(url);
  vi.stubGlobal("location", location);
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <OnboardingReconnect exposure="vpn" addresses={addresses} />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe("reconnection preview", () => {
  it.each([
    ["http://203.0.113.7:9000", "Expect this tab to disconnect"],
    ["http://100.64.1.2:9000", "remains a listener address"],
    ["http://100.64.1.2:8080", "Expect this tab to disconnect"],
    ["http://[::1]:9000", "Expect this tab to disconnect"],
    ["http://127.0.0.1:8080", "uses the local address"],
    ["https://admin.example.com", "may disconnect"],
  ])("describes what happens to a tab at %s", async (url, message) => {
    vi.mocked(request).mockResolvedValue({ dashboard_listen: [":9000"] });
    preview(url);
    expect(await screen.findByText(new RegExp(message))).toBeVisible();
  });

  it("brackets IPv6 and omits credentials in the current URL", async () => {
    vi.mocked(request).mockResolvedValue({ dashboard_listen: [":9000"] });
    preview("http://admin:secret@203.0.113.7:9000/?token=abc", ["fd7a::1"]);
    expect(await screen.findByText(/http:\/\/\[fd7a::1\]:9000/)).toBeVisible();
    expect(document.body).not.toHaveTextContent(/secret|token=abc/);
  });

  it("shows no VPN address for a link-local interface", async () => {
    vi.mocked(request).mockResolvedValue({ dashboard_listen: [":9000"] });
    preview("http://203.0.113.7:9000", ["fe80::1"]);
    expect(await screen.findByText(/no address that can be/)).toBeVisible();
    expect(document.body).not.toHaveTextContent("http://[fe80");
  });

  it("shows no address when the current port cannot be read", async () => {
    vi.mocked(request).mockRejectedValue(new Error("offline"));
    preview("http://203.0.113.7:9000");
    expect(await screen.findByRole("alert")).toHaveTextContent("offline");
    expect(screen.queryByText(/100\.64\.1\.2/)).toBeNull();
  });
});
