import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Icon } from "../components/Icon";
import { InstanceScreen } from "../components/InstanceScreen";
import { TOTPForm } from "../components/TOTPForm";
import { AsyncForm, ErrorMessage, Field, FormLabel } from "../components/ui";
import { text } from "../lib/project";
import { useSession } from "../providers/SessionProvider";
import { request } from "../services/api";
import type { PlatformPolicies } from "../services/types";
import { OnboardingNetwork } from "./OnboardingNetwork";
import type { NetworkInfo } from "./OnboardingNetwork";
import { useGitHubManifest } from "./useGitHubManifest";
import "./OnboardingView.css";

const headings = {
  code: ["Access", "Enter your setup code"],
  account: ["Account", "Create the administrator"],
  mode: ["Preferences", "How will you use Startship?"],
  session: ["Account", "Open your admin session"],
  totp: ["Security", "Protect your account"],
  network: ["Networking", "Make Startship reachable"],
  github: ["Integrations", "Connect a GitHub App"],
} as const;

type Step = keyof typeof headings;
type Mode = "solo" | "team";
const initialAccount = {
  username: "",
  display_name: "",
  email: "",
  password: "",
  repeat: "",
};

function ContinueButton({ children = "Continue" }: { children?: string }) {
  return (
    <button className="primary button-brand button-lg" type="submit">
      {children}
    </button>
  );
}

export function OnboardingView() {
  const session = useSession();
  const navigate = useNavigate();
  const [step, setStep] = useState<Step>(
    session.tokenRequired ? "code" : "account",
  );
  const [token, setToken] = useState("");
  const [account, setAccount] = useState(initialAccount);
  const [workspaceName, setWorkspaceName] = useState<string>();
  const [mode, setMode] = useState<Mode>("solo");
  const [workspaceId, setWorkspaceId] = useState("");
  const [detected, setDetected] = useState<NetworkInfo>();
  const [reconnect, setReconnect] = useState<string>();
  const [sessionError, setSessionError] = useState<unknown>();
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => heading.current?.focus(), [step]);

  const owner = account.display_name.trim() || account.username.trim();
  const suggestedName = owner ? `${owner}'s Workspace` : "";
  const finish = () => {
    navigate(workspaceId ? `/workspace/${workspaceId}` : "/workspaces", {
      replace: true,
    });
    session.completeOnboarding();
  };
  const advance = async () => {
    await session.refreshSession();
    setSessionError(undefined);
    setStep("totp");
  };

  return (
    <InstanceScreen className="onboarding-screen">
      <div className="instance-body onboarding-body">
        <header className="onboarding-heading">
          <div className="onboarding-kicker">
            Instance setup <span aria-hidden="true">/</span> {headings[step][0]}
          </div>
          <h1 ref={heading} tabIndex={-1}>
            {headings[step][1]}
          </h1>
        </header>
        {step === "code" && (
          <AsyncForm
            key="code"
            clearErrorOnChange
            onSubmit={async (form) => {
              const value = text(form, "token").trim();
              const data = await request<NetworkInfo & { ok: boolean }>(
                "setup/verify",
                { token: value },
              );
              setToken(value);
              setDetected(data);
              setStep("account");
            }}
          >
            <p>
              Run <code>sudo startship setup token</code> on the server to view
              or regenerate it.
            </p>
            <Field
              className="field-lg onboarding-code"
              label="Setup code"
              name="token"
              defaultValue={token}
              placeholder="XXXX-XXXX-XXXX-XXXX"
              autoComplete="off"
              autoCapitalize="characters"
              spellCheck={false}
              required
            />
            <ContinueButton />
          </AsyncForm>
        )}
        {step === "account" && (
          <AsyncForm
            key="account"
            clearErrorOnChange
            onSubmit={async () => {
              if (!account.username.trim())
                throw new Error("Enter a username.");
              if (account.password !== account.repeat)
                throw new Error("Passwords do not match.");
              const bytes = new TextEncoder().encode(account.password).length;
              if (bytes < 8 || bytes > 72)
                throw new Error("Password must be 8–72 bytes.");
              setStep("mode");
            }}
          >
            <p>
              This account manages the instance. We’ll create a personal
              workspace for you to start deploying.
            </p>
            <div className="onboarding-fields">
              <Field
                className="field-lg"
                label="Username"
                name="username"
                autoComplete="username"
                required
                maxLength={100}
                value={account.username}
                onChange={(e) =>
                  setAccount({ ...account, username: e.target.value })
                }
              />
              <Field
                className="field-lg"
                label="Display name"
                name="display_name"
                autoComplete="name"
                maxLength={100}
                value={account.display_name}
                onChange={(e) =>
                  setAccount({ ...account, display_name: e.target.value })
                }
              />
            </div>
            <Field
              className="field-lg"
              label="Email (optional)"
              name="email"
              type="email"
              autoComplete="email"
              maxLength={254}
              value={account.email}
              onChange={(e) =>
                setAccount({ ...account, email: e.target.value })
              }
            />
            <div className="onboarding-fields">
              <Field
                className="field-lg"
                label="Password"
                name="password"
                type="password"
                autoComplete="new-password"
                required
                value={account.password}
                onChange={(e) =>
                  setAccount({ ...account, password: e.target.value })
                }
              />
              <Field
                className="field-lg"
                label="Repeat password"
                name="repeat_password"
                type="password"
                autoComplete="new-password"
                required
                value={account.repeat}
                onChange={(e) =>
                  setAccount({ ...account, repeat: e.target.value })
                }
              />
            </div>
            <Field
              className="field-lg"
              label="Personal workspace name"
              name="workspace_name"
              placeholder="Your personal workspace"
              value={workspaceName ?? suggestedName}
              onChange={(e) => setWorkspaceName(e.target.value)}
            />
            <ContinueButton />
            {session.tokenRequired && (
              <button
                className="ghost"
                type="button"
                onClick={() => setStep("code")}
              >
                Back to setup code
              </button>
            )}
          </AsyncForm>
        )}
        {step === "mode" && (
          <AsyncForm
            key="mode"
            onSubmit={async () => {
              const created = await request<{ workspace_id?: string }>(
                "setup",
                {
                  token,
                  username: account.username.trim(),
                  display_name: account.display_name.trim(),
                  email: account.email.trim(),
                  password: account.password,
                  workspace_name: workspaceName?.trim() || suggestedName,
                  mode,
                },
              );
              session.startOnboarding();
              setWorkspaceId(created.workspace_id ?? "");
              setToken("");
              setAccount(initialAccount);
              try {
                await advance();
              } catch (error) {
                setSessionError(error);
                setStep("session");
              }
            }}
          >
            <div
              className="onboarding-choices"
              role="radiogroup"
              aria-label="Starting preset"
            >
              <FormLabel className="onboarding-choice">
                <input
                  type="radio"
                  name="mode"
                  value="solo"
                  checked={mode === "solo"}
                  onChange={() => setMode("solo")}
                />
                <Icon name="user" />
                <span>
                  <strong>
                    Solo <small>Just me</small>
                  </strong>
                  <span>
                    Set up project domains without workspace approval or DNS
                    verification.
                  </span>
                </span>
              </FormLabel>
              <FormLabel className="onboarding-choice">
                <input
                  type="radio"
                  name="mode"
                  value="team"
                  checked={mode === "team"}
                  onChange={() => setMode("team")}
                />
                <Icon name="users" />
                <span>
                  <strong>
                    Team <small>With a team</small>
                  </strong>
                  <span>
                    Verify domain ownership and restrict projects to approved
                    workspace domains.
                  </span>
                </span>
              </FormLabel>
            </div>
            <p>
              These are just starting presets — you can change any policy or add
              teammates whenever you want.
            </p>
            <ContinueButton>Create account</ContinueButton>
            <button
              className="ghost"
              type="button"
              onClick={() => setStep("account")}
            >
              Back to account
            </button>
          </AsyncForm>
        )}
        {step === "session" && (
          <AsyncForm key="session" onSubmit={advance}>
            <p>
              Your account is ready. Reconnect your session to continue setup.
            </p>
            <ErrorMessage error={sessionError} />
            <ContinueButton>Retry session</ContinueButton>
          </AsyncForm>
        )}
        {step === "totp" && (
          <OnboardingTOTP onNext={() => setStep("network")} />
        )}
        {step === "network" && (
          <OnboardingNetwork
            initial={detected}
            mode={mode}
            onNext={(url) => {
              setReconnect(url);
              setStep("github");
            }}
          />
        )}
        {step === "github" && (
          <OnboardingGitHub
            workspaceId={workspaceId}
            reconnect={reconnect}
            onFinish={finish}
          />
        )}
      </div>
    </InstanceScreen>
  );
}

function OnboardingTOTP({ onNext }: { onNext: () => void }) {
  const [enrolling, setEnrolling] = useState(false);
  const [enforce, setEnforce] = useState(false);
  const [enrolled, setEnrolled] = useState(false);
  const [policyError, setPolicyError] = useState<unknown>();
  async function enforcePolicy() {
    const current = await request<PlatformPolicies>("system/policies");
    await request(
      "system/policies",
      {
        security: { ...current.security, require_totp: true },
      },
      "PUT",
    );
    onNext();
  }
  if (enrolled)
    return (
      <AsyncForm onSubmit={enforcePolicy}>
        <p>
          Your account has 2FA. The instance-wide requirement has not been saved
          yet.
        </p>
        <ErrorMessage error={policyError} />
        <ContinueButton>Retry requirement</ContinueButton>
        <button className="ghost" type="button" onClick={onNext}>
          Continue without requiring 2FA
        </button>
      </AsyncForm>
    );
  return (
    <div className="onboarding-stack">
      <p>
        Two-factor authentication (2FA) adds a code from your authenticator app
        when you sign in.
      </p>
      {enrolling ? (
        <>
          <label className="inline-check">
            <input
              type="checkbox"
              checked={enforce}
              onChange={(e) => setEnforce(e.target.checked)}
            />
            <span>Require 2FA for all users on this instance</span>
          </label>
          <TOTPForm
            mode="enroll"
            large
            onComplete={async () => {
              if (!enforce) return onNext();
              try {
                await enforcePolicy();
              } catch (error) {
                setPolicyError(error);
                setEnrolled(true);
              }
            }}
            onCancel={() => setEnrolling(false)}
          />
        </>
      ) : (
        <>
          <button
            className="primary button-brand button-lg"
            type="button"
            onClick={() => setEnrolling(true)}
          >
            Enable 2FA
          </button>
          <button className="ghost" type="button" onClick={onNext}>
            Skip for now
          </button>
        </>
      )}
    </div>
  );
}

function OnboardingGitHub({
  workspaceId,
  reconnect,
  onFinish,
}: {
  workspaceId: string;
  reconnect?: string;
  onFinish: () => void;
}) {
  const manifest = useGitHubManifest();
  return (
    <AsyncForm
      disabled={manifest.isPending}
      onSubmit={(form) =>
        manifest.mutateAsync({
          workspace_id: workspaceId,
          organization: text(form, "organization").trim(),
        })
      }
    >
      <p>
        Connect GitHub to deploy from repositories in your workspace. You can
        also do this later from Integrations.
      </p>
      {reconnect && (
        <p className="onboarding-note">
          If the listener change disconnected this tab, open{" "}
          <a href={`${reconnect}/#/workspace/${workspaceId}/integrations`}>
            {reconnect}
          </a>{" "}
          and sign in again to connect GitHub.
        </p>
      )}
      <Field
        className="field-lg"
        label="GitHub organization (optional)"
        name="organization"
        placeholder="Leave blank to use your own account"
        autoComplete="off"
      />
      <button className="primary button-brand button-lg" type="submit">
        <Icon name="github" />{" "}
        {manifest.isPending ? "Opening GitHub…" : "Create GitHub App"}
      </button>
      <button className="ghost" type="button" onClick={onFinish}>
        Finish setup
      </button>
    </AsyncForm>
  );
}
