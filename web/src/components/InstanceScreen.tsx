import type { ReactNode } from "react";
import { ErrorMessage, ThemeButton } from "./ui";
import "./InstanceScreen.css";

export function InstanceScreen({
  children,
  className = "",
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <div className={`instance-screen focus-neutral ${className}`}>
      <header className="instance-header">
        <span role="img" aria-label="Startship">
          <img
            className="instance-logo-dark"
            src="/logo-brand.svg"
            alt=""
            width="142"
            height="32"
          />
          <img
            className="instance-logo-light"
            src="/logo-on-light.svg"
            alt=""
            width="142"
            height="32"
          />
        </span>
        <ThemeButton className="button-clear-hover" />
      </header>
      <main className="instance-main">
        <div className="instance-card">
          {children}
          <footer className="instance-host">{window.location.host}</footer>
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

export function InstanceErrorScreen({ error }: { error: unknown }) {
  return (
    <InstanceScreen>
      <div className="instance-body">
        <h1>Could not load Startship</h1>
        <ErrorMessage error={error} />
      </div>
    </InstanceScreen>
  );
}
