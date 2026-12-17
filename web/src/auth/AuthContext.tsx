import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { api } from "../api/api";
import { ApiError, onUnauthorized } from "../api/client";
import type { Info } from "../api/types";

type AuthState =
  | { kind: "loading" }
  | { kind: "anonymous"; expired?: boolean }
  | { kind: "error"; error: unknown }
  | { kind: "ready"; info: Info };

interface AuthValue {
  state: AuthState;
  login(password: string): Promise<void>;
  logout(): Promise<void>;
  retry(): void;
}

const AuthContext = createContext<AuthValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const qc = useQueryClient();
  const [state, setState] = useState<AuthState>({ kind: "loading" });

  const load = useCallback(async () => {
    setState({ kind: "loading" });
    try {
      setState({ kind: "ready", info: await api.session() });
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) setState({ kind: "anonymous" });
      else setState({ kind: "error", error: err });
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  useEffect(() => onUnauthorized(() => {
    qc.clear();
    setState((s) => (s.kind === "ready" ? { kind: "anonymous", expired: true } : s));
  }), [qc]);

  const value = useMemo<AuthValue>(() => ({
    state,
    async login(password) {
      setState({ kind: "ready", info: await api.login(password) });
    },
    async logout() {
      try { await api.logout(); } finally {
        qc.clear();
        setState({ kind: "anonymous" });
      }
    },
    retry() { void load(); },
  }), [load, qc, state]);

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthValue {
  const v = useContext(AuthContext);
  if (!v) throw new Error("useAuth outside AuthProvider");
  return v;
}

/** What the signed-in service reports about itself; only valid under the shell. */
export function useInfo(): Info {
  const { state } = useAuth();
  if (state.kind !== "ready") throw new Error("useInfo without a session");
  return state.info;
}
