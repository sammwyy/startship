import type { ReactNode } from "react";
import { Icon } from "./Icon";
import { ThemeButton } from "./ui";
import "./InstanceScreen.css";

export function InstanceScreen({ children }: { children: ReactNode }) {
  return (
    <div className="instance-screen">
      <header className="instance-header">
        <span role="img" aria-label="Startship">
          <img
            className="instance-logo-dark"
            src="/logo-brand.svg"
            alt=""
            width="120"
            height="27"
          />
          <img
            className="instance-logo-light"
            src="/logo-on-light.svg"
            alt=""
            width="120"
            height="27"
          />
        </span>
        <ThemeButton />
      </header>
      <main className="instance-main">
        <div className="instance-card">
          <div className="instance-label-row">
            <Icon name="server" />
            Self-hosted instance
          </div>
          {children}
          <footer className="instance-host">
            <span>Instance host</span>
            <code>{window.location.host}</code>
          </footer>
        </div>
      </main>
    </div>
  );
}

export function BootScreen() {
  return (
    <InstanceScreen>
      <div
        className="instance-body"
        role="status"
        aria-label="Loading Startship"
      >
        <h1>Loading Startship</h1>
        <p>Checking access to this instance.</p>
        <div className="instance-progress" aria-hidden="true" />
      </div>
    </InstanceScreen>
  );
}
