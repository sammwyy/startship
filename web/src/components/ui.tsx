import { useState } from "react";
import type {
  FormEvent,
  InputHTMLAttributes,
  LabelHTMLAttributes,
  ReactNode,
  SelectHTMLAttributes,
} from "react";
import { Icon } from "./Icon";
import { setThemePreference, useAppliedTheme } from "../lib/theme";

export { Loading } from "./Skeleton";

export function FormLabel({
  className,
  ...props
}: LabelHTMLAttributes<HTMLLabelElement>) {
  return (
    <label
      className={className ? `form-label ${className}` : "form-label"}
      {...props}
    />
  );
}

export function Field({
  label,
  ...props
}: InputHTMLAttributes<HTMLInputElement> & { label: string }) {
  return (
    <FormLabel>
      {label}
      <input {...props} />
    </FormLabel>
  );
}
export function SelectField({
  label,
  children,
  ...props
}: SelectHTMLAttributes<HTMLSelectElement> & { label: string }) {
  return (
    <FormLabel>
      {label}
      <select {...props}>{children}</select>
    </FormLabel>
  );
}

export function CopyButton({
  value,
  children,
  onCopyError,
}: {
  value: string;
  children: ReactNode;
  onCopyError?: () => string;
}) {
  const [status, setStatus] = useState("");
  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setStatus("Copied.");
    } catch {
      setStatus(onCopyError?.() ?? "Couldn’t copy automatically.");
    }
  }
  return (
    <div className="copy-action">
      <button type="button" onClick={copy}>
        {children}
      </button>
      <p className="copy-feedback" role="status">
        {status}
      </p>
    </div>
  );
}

export function Badge({ status }: { status?: string }) {
  return (
    <span className={`badge ${status || "idle"}`}>
      {status || "Not deployed"}
    </span>
  );
}
export function Empty({
  title,
  children,
}: {
  title: string;
  children: ReactNode;
}) {
  return (
    <div className="panel empty">
      <span className="card-icon">
        <Icon name="box" />
      </span>
      <strong>{title}</strong>
      {children}
    </div>
  );
}
export function ErrorMessage({ error }: { error: unknown }) {
  return error ? (
    <div className="form-error" role="alert">
      {error instanceof Error ? error.message : String(error)}
    </div>
  ) : null;
}
export function AsyncForm({
  onSubmit,
  children,
  className,
  fieldsClassName,
  disabled = false,
  clearErrorOnChange = false,
}: {
  onSubmit: (data: FormData, form: HTMLFormElement) => Promise<unknown>;
  children: ReactNode;
  className?: string;
  fieldsClassName?: string;
  disabled?: boolean;
  clearErrorOnChange?: boolean;
}) {
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>();
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving || disabled) return;
    const form = event.currentTarget;
    const data = new FormData(form);
    setSaving(true);
    setError(undefined);
    try {
      await onSubmit(data, form);
    } catch (err) {
      setError(err);
    } finally {
      setSaving(false);
    }
  }
  return (
    <form
      className={className}
      onSubmit={submit}
      onChange={clearErrorOnChange ? () => setError(undefined) : undefined}
    >
      <fieldset
        className={
          fieldsClassName ? `form-fields ${fieldsClassName}` : "form-fields"
        }
        disabled={disabled || saving}
      >
        {children}
      </fieldset>
      <ErrorMessage error={error} />
    </form>
  );
}
export function ThemeButton({ className = "" }: { className?: string }) {
  const next = useAppliedTheme() === "light" ? "dark" : "light";
  return (
    <button
      type="button"
      className={className ? `theme-toggle ${className}` : "theme-toggle"}
      aria-label={`Switch to ${next} theme`}
      onClick={() => setThemePreference(next)}
    >
      <Icon name={next === "light" ? "sun" : "moon"} />
      <span>{next === "light" ? "Light" : "Dark"}</span>
    </button>
  );
}
