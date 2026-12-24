import { createContext, useContext, useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { QueryClient } from "@tanstack/react-query";
import {
  beginSessionChange,
  request,
  setCredentialRotation,
} from "../services/api";
import type { TOTPChallenge } from "../services/api";
import type { Scoped, User } from "../services/types";

export interface AccountChanges {
  current_password: string;
  username?: string;
  display_name?: string;
  email?: string;
  new_password?: string;
}

interface SetupStatus {
  required: boolean;
  completed?: boolean;
  token_required?: boolean;
}

interface Session {
  user: User | null;
  loading: boolean;
  setupRequired: boolean;
  tokenRequired: boolean;
  onboardingActive: boolean;
  error: Error | null;
  temporaryPassword: string;
  totp: TOTPChallenge | null;
  completeTOTP: () => Promise<void>;
  login: (username: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
  startOnboarding: () => void;
  refreshSession: () => Promise<void>;
  completeOnboarding: () => void;
  updateAccount: (changes: AccountChanges) => Promise<void>;
  can: (permission: string, scope?: Scoped) => boolean;
}
const Context = createContext<Session | null>(null);
export const useSession = () => useContext(Context)!;

async function cacheSession(client: QueryClient, account: User | null) {
  beginSessionChange();
  await client.cancelQueries();
  client.setQueryData<SetupStatus>(["setup"], (current) => ({
    ...current,
    required: false,
    token_required: false,
  }));
  client.setQueryData(["me"], account);
  client.removeQueries({
    predicate: (query) => !["setup", "me"].includes(String(query.queryKey[0])),
  });
}

export function SessionProvider({ children }: { children: ReactNode }) {
  const client = useQueryClient();
  const [temporaryPassword, setTemporaryPassword] = useState("");
  const [totp, setTOTP] = useState<TOTPChallenge | null>(null);
  const [onboardingActive, setOnboardingActive] = useState(false);
  const recentPassword = useRef("");
  const setup = useQuery({
    queryKey: ["setup"],
    queryFn: () => request<SetupStatus>("setup"),
    staleTime: Infinity,
  });
  const me = useQuery({
    queryKey: ["me"],
    queryFn: () => request<User>("me"),
    enabled: !!setup.data && !setup.data.required,
    retry: false,
    staleTime: Infinity,
  });
  useEffect(() => {
    const expire = () => {
      void cacheSession(client, null);
      setTemporaryPassword("");
      setTOTP(null);
      setOnboardingActive(false);
      recentPassword.current = "";
    };
    const challenge = (event: Event) =>
      setTOTP((event as CustomEvent<TOTPChallenge>).detail);
    window.addEventListener("session-expired", expire);
    window.addEventListener("session-totp", challenge);
    return () => {
      window.removeEventListener("session-expired", expire);
      window.removeEventListener("session-totp", challenge);
    };
  }, [client]);
  const user = me.data ?? null;
  async function login(username: string, password: string) {
    const result = await request<{ totp?: TOTPChallenge }>("login", {
      username,
      password,
    });
    beginSessionChange();
    if (result.totp) {
      recentPassword.current = password;
      setTOTP(result.totp);
      return;
    }
    const account = await request<User>("me");
    setTemporaryPassword(account.must_change_password ? password : "");
    await cacheSession(client, account);
  }
  async function refreshSession() {
    beginSessionChange();
    const account = await request<User>("me");
    await cacheSession(client, account);
    client.setQueryData<SetupStatus>(["setup"], {
      required: false,
      completed: true,
      token_required: false,
    });
  }
  async function completeTOTP() {
    beginSessionChange();
    const account = await request<User>("me");
    setTemporaryPassword(
      account.must_change_password ? recentPassword.current : "",
    );
    recentPassword.current = "";
    await cacheSession(client, account);
    setTOTP(null);
  }
  async function logout() {
    beginSessionChange();
    await request("logout", {});
    await cacheSession(client, null);
    setTemporaryPassword("");
    recentPassword.current = "";
    setTOTP(null);
    setOnboardingActive(false);
  }
  async function updateAccount(changes: AccountChanges) {
    const rotatesCredentials =
      !!changes.new_password ||
      (changes.username !== undefined &&
        changes.username.trim() !== user?.username);
    if (rotatesCredentials) setCredentialRotation(true);
    try {
      await client.cancelQueries();
      const account = await request<
        Pick<User, "id" | "username" | "display_name" | "email">
      >("me", changes, "PATCH");
      client.setQueryData<User | null>(["me"], (current) =>
        current
          ? {
              ...current,
              ...account,
              must_change_password: changes.new_password
                ? false
                : current.must_change_password,
            }
          : current,
      );
      setTemporaryPassword("");
      await client.invalidateQueries({ queryKey: ["me"], exact: true });
    } finally {
      if (rotatesCredentials) setCredentialRotation(false);
    }
  }
  return (
    <Context.Provider
      value={{
        user,
        temporaryPassword,
        totp,
        completeTOTP,
        login,
        logout,
        onboardingActive,
        startOnboarding: () => setOnboardingActive(true),
        refreshSession,
        completeOnboarding: () => setOnboardingActive(false),
        updateAccount,
        loading:
          setup.isPending ||
          (!!setup.data && !setup.data.required && me.isPending),
        setupRequired: setup.data?.required ?? false,
        tokenRequired: setup.data?.token_required ?? false,
        error: setup.error,
        can: (permission, scope) =>
          !!(scope ? scope.permissions : user?.permissions)?.includes(
            permission,
          ),
      }}
    >
      {children}
    </Context.Provider>
  );
}
