import { useState } from "react";
import { text } from "../lib/project";
import { request } from "../services/api";
import { AsyncForm, Field } from "./ui";

export interface TOTPStatus {
  enabled: boolean;
  required: boolean;
}

interface Enrollment {
  secret: string;
  qr_png: string;
}

function CodeField({ signIn }: { signIn: boolean }) {
  return (
    <Field
      className={signIn ? "totp-code field-lg" : "totp-code"}
      label="Authenticator code"
      name="code"
      autoComplete="one-time-code"
      inputMode="numeric"
      pattern="[0-9]{6}"
      maxLength={6}
      required
    />
  );
}

export function TOTPForm({
  mode,
  signIn = false,
  onComplete,
  onCancel,
}: {
  mode: "enroll" | "verify" | "disable";
  signIn?: boolean;
  onComplete: () => Promise<unknown>;
  onCancel: () => void;
}) {
  const [enrollment, setEnrollment] = useState<Enrollment>();
  const start = mode === "enroll" && !enrollment;
  return (
    <AsyncForm
      key={start ? "start" : mode}
      className="totp-form"
      onSubmit={async (form) => {
        if (start) {
          const data = await request<Enrollment>("totp/enroll", {
            password: text(form, "password"),
          });
          setEnrollment(data);
          return;
        }
        const action = mode === "enroll" ? "confirm" : mode;
        await request(`totp/${action}`, {
          code: text(form, "code"),
          ...(mode === "disable" && { password: text(form, "password") }),
        });
        await onComplete();
      }}
    >
      {enrollment && (
        <div className="totp-enrollment">
          <img
            src={`data:image/png;base64,${enrollment.qr_png}`}
            width="152"
            height="152"
            alt="Scan with your authenticator app"
          />
          <div>
            <p>
              Scan with your authenticator app, then enter the code it shows.
            </p>
            <details>
              <summary>Enter a setup key instead</summary>
              <code>{enrollment.secret}</code>
            </details>
          </div>
        </div>
      )}
      {(start || mode === "disable") && (
        <Field
          className={signIn ? "field-lg" : undefined}
          label="Current password"
          name="password"
          type="password"
          autoComplete="current-password"
          required
        />
      )}
      {!start && <CodeField signIn={signIn} />}
      <button
        type="submit"
        className={signIn ? "primary button-brand button-lg" : "primary"}
      >
        {start
          ? "Continue"
          : mode === "enroll"
            ? "Enable and continue"
            : mode === "disable"
              ? "Disable two-factor authentication"
              : "Verify and sign in"}
      </button>
      <div className="totp-secondary">
        {enrollment && (
          <button
            className="ghost"
            type="button"
            onClick={() => setEnrollment(undefined)}
          >
            Start over
          </button>
        )}
        <button className="ghost" type="button" onClick={onCancel}>
          {mode === "verify" ? "Back to sign in" : "Cancel"}
        </button>
      </div>
    </AsyncForm>
  );
}
