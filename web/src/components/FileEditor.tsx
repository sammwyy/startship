import { useEffect, useRef } from "react";
import { EditorState, type Extension } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { StreamLanguage } from "@codemirror/language";
import { oneDark } from "@codemirror/theme-one-dark";
import { basicSetup } from "codemirror";
import { useAppliedTheme } from "../lib/theme";

export function fileLanguage(name: string) {
  const n = (name.split("/").pop() || "").toLowerCase();
  if (/^dockerfile([.-]|$)/.test(n)) return "dockerfile";
  if (/^\.env([.-]|$)/.test(n)) return "env";
  const ext = n.split(".").pop() || "";
  return { yml: "yaml", conf: "nginx", bash: "sh", zsh: "sh" }[ext] || ext;
}

export async function loadFileSyntax(name: string): Promise<Extension> {
  const language = fileLanguage(name);
  switch (language) {
    case "json":
      return (await import("@codemirror/lang-json")).json();
    case "yaml":
      return (await import("@codemirror/lang-yaml")).yaml();
    case "js":
    case "mjs":
    case "cjs":
    case "jsx":
    case "ts":
    case "tsx":
      return (await import("@codemirror/lang-javascript")).javascript({
        typescript: language === "ts" || language === "tsx",
        jsx: language === "jsx" || language === "tsx",
      });
    case "css":
      return (await import("@codemirror/lang-css")).css();
    case "html":
      return (await import("@codemirror/lang-html")).html();
    case "md":
      return (await import("@codemirror/lang-markdown")).markdown();
    case "xml":
      return (await import("@codemirror/lang-xml")).xml();
    case "sql":
      return (await import("@codemirror/lang-sql")).sql();
    case "dockerfile":
      return StreamLanguage.define(
        (await import("@codemirror/legacy-modes/mode/dockerfile")).dockerFile,
      );
    case "nginx":
      return StreamLanguage.define(
        (await import("@codemirror/legacy-modes/mode/nginx")).nginx,
      );
    case "env":
    case "ini":
      return StreamLanguage.define(
        (await import("@codemirror/legacy-modes/mode/properties")).properties,
      );
    case "sh":
      return StreamLanguage.define(
        (await import("@codemirror/legacy-modes/mode/shell")).shell,
      );
    case "toml":
      return StreamLanguage.define(
        (await import("@codemirror/legacy-modes/mode/toml")).toml,
      );
    default:
      return [];
  }
}

export function fileFormatter(name: string) {
  const language = fileLanguage(name);
  switch (language) {
    case "json":
    case "js":
    case "jsx":
    case "mjs":
    case "cjs":
      return {
        parser: language === "json" ? "json" : "babel",
        plugins: () =>
          Promise.all([
            import("prettier/plugins/babel"),
            import("prettier/plugins/estree"),
          ]),
      };
    case "ts":
    case "tsx":
      return {
        parser: "typescript",
        plugins: () =>
          Promise.all([
            import("prettier/plugins/typescript"),
            import("prettier/plugins/estree"),
          ]),
      };
    case "yaml":
      return {
        parser: "yaml",
        plugins: () => Promise.all([import("prettier/plugins/yaml")]),
      };
    case "css":
      return {
        parser: "css",
        plugins: () => Promise.all([import("prettier/plugins/postcss")]),
      };
    case "html":
      return {
        parser: "html",
        plugins: () => Promise.all([import("prettier/plugins/html")]),
      };
    case "md":
      return {
        parser: "markdown",
        plugins: () => Promise.all([import("prettier/plugins/markdown")]),
      };
    default:
      return undefined;
  }
}

export async function formatFile(name: string, value: string) {
  const config = fileFormatter(name);
  if (!config) return value;
  const [prettier, plugins] = await Promise.all([
    import("prettier/standalone"),
    config.plugins(),
  ]);
  return prettier.format(value, {
    parser: config.parser,
    plugins: plugins.map((module) => module.default),
  });
}

export default function FileEditor({
  name,
  syntax,
  value,
  readOnly,
  onChange,
}: {
  name: string;
  syntax: Extension;
  value: string;
  readOnly: boolean;
  onChange: (value: string) => void;
}) {
  const root = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView>(null);
  const theme = useAppliedTheme();
  const current = useRef({ value, onChange });
  useEffect(() => {
    current.current = { value, onChange };
    const editor = view.current;
    if (editor && editor.state.doc.toString() !== value) {
      editor.dispatch({
        changes: { from: 0, to: editor.state.doc.length, insert: value },
      });
    }
  }, [value, onChange]);
  useEffect(() => {
    const editor = new EditorView({
      parent: root.current!,
      state: EditorState.create({
        doc: current.current.value,
        extensions: [
          basicSetup,
          syntax,
          theme === "dark" ? oneDark : [],
          EditorState.readOnly.of(readOnly),
          EditorView.editable.of(!readOnly),
          EditorView.contentAttributes.of({
            "aria-label": name,
            spellcheck: "false",
          }),
          EditorView.updateListener.of((update) => {
            if (update.docChanged)
              current.current.onChange(update.state.doc.toString());
          }),
        ],
      }),
    });
    view.current = editor;
    return () => {
      view.current = null;
      editor.destroy();
    };
  }, [name, syntax, theme, readOnly]);
  return <div className="files-code" ref={root} />;
}
