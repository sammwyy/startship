import { lazy, Suspense, useEffect, useRef, useState } from "react";
import type { KeyboardEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import { useSession } from "../providers/SessionProvider";
import { useUI } from "../providers/UIProvider";
import { request } from "../services/api";
import type { Project, Release, Workspace } from "../services/types";
import {
  dashboardCommands,
  contextualCommands,
  searchCommands,
  useWorkspaceCommands,
} from "../lib/commandPalette";
import type { Command, CommandAction } from "../lib/commandPalette";
import {
  setThemePreference,
  setThemeStyle,
  useAppliedTheme,
  useThemeStyle,
} from "../lib/theme";
import { Icon } from "./Icon";
import "./CommandPalette.css";

const FileExplorer = lazy(() => import("./FileExplorer"));
const TerminalDialog = lazy(() => import("./TerminalDialog"));
const mac = /Mac|iPhone|iPad/.test(navigator.platform);
export const commandShortcut = mac ? "⌘K" : "Ctrl+K";
export const commandKeyShortcuts = "Meta+K Control+K";

function PaletteSearch({
  workspaces,
  workspacesPending,
  workspacesError,
  workspace,
  project,
  run,
  close,
}: {
  workspaces: Workspace[];
  workspacesPending: boolean;
  workspacesError: boolean;
  workspace?: Workspace;
  project?: Project;
  run: (action: CommandAction) => void;
  close: () => void;
}) {
  const { user, can } = useSession();
  const light = useAppliedTheme() === "light";
  const carbon = useThemeStyle() === "carbon";
  const index = useWorkspaceCommands(workspaces, can);
  const [query, setQuery] = useState("");
  const [selectedId, setSelectedId] = useState<string>();
  const commands = [
    ...contextualCommands(workspace, project, can),
    ...dashboardCommands(
      workspaces,
      can,
      !!user?.platform_admin,
      light,
      carbon,
    ).map((command) => ({ ...command, group: "General" })),
    ...index.commands.map((command) => ({
      ...command,
      group: "All workspaces",
    })),
  ];
  const unique = new Map<string, Command>();
  for (const command of commands) {
    if (!unique.has(command.id)) unique.set(command.id, command);
  }
  const groups = new Map<string, Command[]>();
  for (const command of searchCommands([...unique.values()], query).slice(
    0,
    60,
  )) {
    const group = command.group || "All workspaces";
    if (!groups.has(group)) groups.set(group, []);
    groups.get(group)!.push(command);
  }
  const results = [...groups.values()].flat();
  const selected = Math.max(
    0,
    results.findIndex((command) => command.id === selectedId),
  );
  const active = results[selected];
  const activeOption = useRef<HTMLDivElement>(null);
  useEffect(() => {
    activeOption.current?.scrollIntoView?.({ block: "nearest" });
  }, [active?.id, selected]);
  function onKeyDown(event: KeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing || !active) return;
    const step =
      event.key === "ArrowDown" ? 1 : event.key === "ArrowUp" ? -1 : 0;
    if (step) {
      event.preventDefault();
      setSelectedId(
        results[(selected + step + results.length) % results.length].id,
      );
    } else if (event.key === "Enter") {
      event.preventDefault();
      if (!event.repeat) run(active.action);
    }
  }
  return (
    <>
      <div className="command-input-row">
        <Icon name="search" />
        <input
          type="text"
          role="combobox"
          aria-label="Search commands and resources"
          aria-autocomplete="list"
          aria-expanded="true"
          aria-controls="command-results"
          aria-activedescendant={
            active ? `command-option-${selected}` : undefined
          }
          autoComplete="off"
          spellCheck={false}
          placeholder="Search across all workspaces…"
          value={query}
          onChange={(event) => {
            setQuery(event.target.value);
            setSelectedId(undefined);
          }}
          onKeyDown={onKeyDown}
        />
        <button
          type="button"
          className="icon-button"
          aria-label="Close command palette"
          onClick={close}
        >
          <Icon name="close" />
        </button>
      </div>
      <div
        className="command-results"
        id="command-results"
        role="listbox"
        aria-label="Matching commands"
      >
        {[...groups].map(([group, commands]) => (
          <div role="group" aria-label={group} key={group}>
            <div className="command-group-label" aria-hidden="true">
              {group}
            </div>
            {commands.map((command) => {
              const i = results.indexOf(command);
              return (
                <div
                  className="command-option"
                  key={command.id}
                  id={`command-option-${i}`}
                  role="option"
                  aria-selected={i === selected}
                  ref={i === selected ? activeOption : undefined}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => run(command.action)}
                >
                  <Icon name={command.icon} />
                  <span className="command-copy">
                    <strong>{command.label}</strong>
                    <small>{command.context}</small>
                  </span>
                  {i === selected && <Icon name="next" />}
                </div>
              );
            })}
          </div>
        ))}
      </div>
      <div className="command-status" role="status">
        {workspacesPending || index.pending
          ? "Loading resources…"
          : workspacesError || index.failed
            ? "Some resources could not be loaded."
            : !results.length
              ? "No matching commands or resources."
              : null}
      </div>
      <footer className="command-footer" aria-hidden="true">
        <span>
          <kbd>↑</kbd>
          <kbd>↓</kbd> Move
        </span>
        <span>
          <kbd>↵</kbd> Open
        </span>
        <span>
          <kbd>Esc</kbd> Close
        </span>
      </footer>
    </>
  );
}

export function CommandPalette({
  open,
  setOpen,
  workspaces,
  workspacesPending,
  workspacesError,
  workspace,
  project,
}: {
  open: boolean;
  setOpen: (open: boolean) => void;
  workspaces: Workspace[];
  workspacesPending: boolean;
  workspacesError: boolean;
  workspace?: Workspace;
  project?: Project;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [runtime, setRuntime] =
    useState<Extract<CommandAction, { target: string }>>();
  const client = useQueryClient();
  const navigate = useNavigate();
  const ui = useUI();
  useEffect(() => {
    const modal = dialog.current;
    if (open && modal && !modal.open) {
      modal.showModal();
      modal.querySelector("input")?.focus();
    }
  }, [open]);
  useEffect(() => {
    function shortcut(event: globalThis.KeyboardEvent) {
      if (
        !(event.metaKey || event.ctrlKey) ||
        event.shiftKey ||
        event.altKey ||
        event.key.toLowerCase() !== "k" ||
        event.isComposing ||
        document.querySelector(
          "dialog[open]:not(#command-palette):not(#navigation-drawer)",
        )
      )
        return;
      event.preventDefault();
      if (event.repeat) return;
      if (dialog.current?.open) {
        dialog.current.close();
        setOpen(false);
      } else {
        setOpen(true);
      }
    }
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, [setOpen]);
  function close() {
    dialog.current?.close();
    setOpen(false);
  }
  function run(action: CommandAction) {
    close();
    switch (action.kind) {
      case "navigate":
        navigate(action.to);
        break;
      case "deploy":
        ui.dialog({
          title: `Deploy ${action.name}?`,
          description: `Queue a new deployment for ${action.name} in ${action.workspace}.`,
          submit: "Deploy",
          onSubmit: async () => {
            const release = await request<Release>(
              `projects/${action.projectId}/deploy`,
              { no_cache: false },
            );
            void client.invalidateQueries();
            navigate(
              `/project/${action.projectId}/deployments?release=${encodeURIComponent(release.id)}`,
            );
            ui.notify("Project deployment queued");
          },
        });
        break;
      case "files":
      case "terminal":
        setRuntime(action);
        break;
      case "theme":
        setThemePreference(action.preference);
        break;
      case "style":
        setThemeStyle(action.style);
        break;
    }
  }
  return (
    <>
      <dialog
        id="command-palette"
        ref={dialog}
        aria-label="Command palette"
        onCancel={(event) => {
          event.preventDefault();
          close();
        }}
        onClick={(event) => {
          if (event.target === event.currentTarget) close();
        }}
      >
        {open && (
          <PaletteSearch
            {...{
              workspaces,
              workspacesPending,
              workspacesError,
              workspace,
              project,
              close,
              run,
            }}
          />
        )}
      </dialog>
      {runtime && (
        <Suspense
          fallback={
            <div className="command-opening" role="status">
              Opening {runtime.kind}…
            </div>
          }
        >
          {runtime.kind === "files" ? (
            <FileExplorer
              target={runtime.target}
              label={runtime.label}
              onClose={() => setRuntime(undefined)}
            />
          ) : (
            <TerminalDialog
              target={runtime.target}
              label={runtime.label}
              onClose={() => setRuntime(undefined)}
            />
          )}
        </Suspense>
      )}
    </>
  );
}
