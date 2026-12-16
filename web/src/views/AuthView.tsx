import { useNavigate } from "react-router-dom";
import { useSession } from "../providers/SessionProvider";
import { AsyncForm, Field } from "../components/ui";
import { InstanceScreen } from "../components/InstanceScreen";
import { TOTPForm } from "../components/TOTPForm";
import { text } from "../lib/project";

export function AuthView() {
  const session = useSession(),
    navigate = useNavigate();
  const force = session.user?.must_change_password,
    setup = session.setupRequired;
  if (session.totp)
    return (
      <InstanceScreen>
        <div className="instance-body">
          <h1>
            {session.totp === "verify"
              ? "Enter your code"
              : "Set up two-factor authentication"}
          </h1>
          <p>
            {session.totp === "verify"
              ? "Use the six-digit code from your authenticator app."
              : "Add this instance to your authenticator app to continue."}
          </p>
          <TOTPForm
            key={session.totp}
            mode={session.totp}
            signIn
            onComplete={session.completeTOTP}
            onCancel={() => void session.logout()}
          />
        </div>
      </InstanceScreen>
    );
  return (
    <InstanceScreen>
      <div className="instance-body">
        <AsyncForm
          key={force ? "rotate" : setup ? "setup" : "login"}
          onSubmit={async (form) => {
            if (force) {
              if (!session.temporaryPassword) {
                await session.logout();
                return;
              }
              const password = text(form, "new_password");
              if (password !== text(form, "confirm"))
                throw new Error("Passwords do not match");
              const bytes = new TextEncoder().encode(password).length;
              if (bytes < 8 || bytes > 72)
                throw new Error("Password must be 8–72 bytes");
              await session.updateAccount({
                current_password: session.temporaryPassword,
                new_password: password,
              });
            } else
              await session.login(
                text(form, "username"),
                text(form, "password"),
                setup,
              );
            navigate("/workspaces");
          }}
        >
          <h1>
            {force
              ? "Change temporary password"
              : setup
                ? "Create the administrator"
                : "Sign in to Startship"}
          </h1>
          <p>
            {force
              ? session.temporaryPassword
                ? "Replace the temporary password to continue."
                : "Please sign in again with the temporary password to complete setup."
              : setup
                ? "Create the administrator account for this server."
                : "Enter your account details to continue."}
          </p>
          {force ? (
            session.temporaryPassword && (
              <>
                <Field
                  className="field-lg"
                  label="New password"
                  name="new_password"
                  type="password"
                  required
                  minLength={8}
                  maxLength={72}
                  autoComplete="new-password"
                />
                <Field
                  className="field-lg"
                  label="Confirm password"
                  name="confirm"
                  type="password"
                  required
                  autoComplete="new-password"
                />
              </>
            )
          ) : (
            <>
              <Field
                className="field-lg"
                label="Username"
                name="username"
                required
                autoComplete="username"
                placeholder="Enter your username"
              />
              <Field
                className="field-lg"
                label="Password"
                name="password"
                type="password"
                required
                minLength={8}
                autoComplete={setup ? "new-password" : "current-password"}
                placeholder="Enter your password"
              />
            </>
          )}
          <button className="primary button-brand button-lg" type="submit">
            {force
              ? session.temporaryPassword
                ? "Set password"
                : "Return to sign in"
              : setup
                ? "Create account"
                : "Sign in"}
          </button>
        </AsyncForm>
      </div>
    </InstanceScreen>
  );
}
