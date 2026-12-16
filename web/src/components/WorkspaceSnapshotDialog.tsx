import { useEffect, useState } from "react";
import { useAppliedTheme } from "../lib/theme";
import {
  renderWorkspaceSnapshotPng,
  type WorkspaceSnapshotData,
} from "../lib/workspaceSnapshot";
import { Icon } from "./Icon";
import { ServiceModal } from "./ServiceUI";
import "./WorkspaceSnapshotDialog.css";

type Theme = WorkspaceSnapshotData["theme"];

export function WorkspaceSnapshotButton({
  capture,
}: {
  capture: (theme: Theme) => WorkspaceSnapshotData;
}) {
  const dashboardTheme = useAppliedTheme();
  const [snapshot, setSnapshot] = useState<WorkspaceSnapshotData>();
  return (
    <>
      <button
        type="button"
        aria-haspopup="dialog"
        onClick={() =>
          setSnapshot(capture(dashboardTheme === "light" ? "light" : "dark"))
        }
      >
        <Icon name="camera" />
        Share snapshot
      </button>
      {snapshot && (
        <WorkspaceSnapshotDialog
          snapshot={snapshot}
          onClose={() => setSnapshot(undefined)}
        />
      )}
    </>
  );
}

function WorkspaceSnapshotDialog({
  snapshot,
  onClose,
}: {
  snapshot: WorkspaceSnapshotData;
  onClose: () => void;
}) {
  const [theme, setTheme] = useState(snapshot.theme);
  const [zoomed, setZoomed] = useState(false);
  const [result, setResult] = useState<{ theme: Theme; url?: string }>();
  useEffect(() => {
    let active = true;
    let url: string | undefined;
    setResult(undefined);
    async function preview() {
      try {
        const png = await renderWorkspaceSnapshotPng({ ...snapshot, theme });
        if (!active) return;
        url = URL.createObjectURL(png);
        setResult({ theme, url });
      } catch {
        if (active) setResult({ theme });
      }
    }
    void preview();
    return () => {
      active = false;
      if (url) URL.revokeObjectURL(url);
    };
  }, [snapshot, theme]);

  const preview = result?.theme === theme ? result : undefined;
  function download() {
    if (!preview?.url) return;
    const link = document.createElement("a");
    link.href = preview.url;
    link.download = `startship-workspace-snapshot-${theme}.png`;
    link.click();
  }

  return (
    <ServiceModal
      title="Private workspace snapshot"
      eyebrow="WORKSPACE TOOLS"
      description="Generated locally in your browser. Names, icons, domains, sources, commits, and dates are replaced with synthetic placeholders. Counts and statuses still reflect this workspace; review the full image before sharing."
      className="workspace-snapshot-dialog"
      onClose={onClose}
    >
      <div className="snapshot-themes" role="group" aria-label="Snapshot theme">
        {(["dark", "light"] as const).map((value) => (
          <button
            key={value}
            type="button"
            aria-pressed={theme === value}
            onClick={() => setTheme(value)}
          >
            <Icon name={value === "dark" ? "moon" : "sun"} />
            {value === "dark" ? "Dark" : "Light"}
          </button>
        ))}
        <button
          type="button"
          className="snapshot-zoom"
          aria-pressed={zoomed}
          onClick={() => setZoomed(!zoomed)}
          disabled={!preview?.url}
        >
          <Icon name="search" />
          Zoom
        </button>
      </div>
      <div
        className={
          zoomed
            ? "snapshot-preview snapshot-preview-zoomed"
            : "snapshot-preview"
        }
        role="region"
        tabIndex={0}
        aria-label="Snapshot preview"
      >
        {preview?.url ? (
          <img
            src={preview.url}
            alt={`${theme === "dark" ? "Dark" : "Light"} workspace snapshot preview`}
          />
        ) : preview ? (
          <p role="alert">Could not generate the snapshot in this browser.</p>
        ) : (
          <p role="status">Generating PNG preview…</p>
        )}
      </div>
      <div className="snapshot-actions">
        <button type="button" onClick={onClose}>
          Close
        </button>
        <button
          type="button"
          className="primary"
          onClick={download}
          disabled={!preview?.url}
        >
          <Icon name="download" />
          Download PNG
        </button>
      </div>
    </ServiceModal>
  );
}
