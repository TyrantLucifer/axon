import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { useQueryClient } from "@tanstack/react-query";
import { AlertCircle, KeyRound, Loader2, LogIn, RefreshCw, ShieldCheck } from "lucide-react";
import { ApiError, api, onUnauthorized } from "../api/client";
import { AxonLogo } from "../components/AxonLogo";
import type { AuthMeResponse, AuthProviderInfo } from "../types";
import { withBasePath } from "../utils/basePath";

export interface AuthContextValue {
  authMe: AuthMeResponse | null;
  loading: boolean;
  logout: () => Promise<void>;
  refresh: () => Promise<void>;
}

const defaultAuthContext: AuthContextValue = {
  authMe: null,
  loading: false,
  logout: async () => {},
  refresh: async () => {},
};

export const AuthContext = createContext<AuthContextValue>(defaultAuthContext);

export function useAuth(): AuthContextValue {
  return useContext(AuthContext);
}

function buildInteractiveLoginUrl(loginUrl: string): string {
  const returnTo =
    typeof window !== "undefined"
      ? `${window.location.pathname}${window.location.search}`
      : withBasePath("/");
  const sep = loginUrl.includes("?") ? "&" : "?";
  return `${withBasePath(loginUrl)}${sep}return_to=${encodeURIComponent(returnTo)}`;
}

function getErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) {
    if (err.status === 401) {
      return "Token 无效或已过期，请核对后重试";
    }
    return err.message || fallback;
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return fallback;
}

export interface AuthGateProps {
  children: ReactNode;
}

export function AuthGate({ children }: AuthGateProps) {
  const queryClient = useQueryClient();
  const [authMe, setAuthMe] = useState<AuthMeResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [sessionExpired, setSessionExpired] = useState(false);

  const [token, setToken] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState("");

  const refresh = useCallback(async () => {
    setLoadError("");
    try {
      const data = await api.authMe();
      setAuthMe(data);
      if (data.authenticated || data.auth_mode === "none") {
        setSessionExpired(false);
        setSubmitError("");
      }
    } catch (err) {
      setLoadError(getErrorMessage(err, "无法连接到 Axon 认证服务"));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  useEffect(() => {
    return onUnauthorized(() => {
      setSessionExpired(true);
      setAuthMe((prev) => {
        if (!prev || prev.auth_mode === "none") return prev;
        return {
          ...prev,
          authenticated: false,
          principal: null,
        };
      });
      void refresh();
    });
  }, [refresh]);

  const logout = useCallback(async () => {
    try {
      await api.authLogout();
    } catch {
      // Proceed to clear client state even if server session already expired.
    }
    queryClient.clear();
    setToken("");
    setSubmitError("");
    setSessionExpired(false);
    setAuthMe((prev) => {
      if (!prev || prev.auth_mode === "none") return prev;
      return {
        ...prev,
        authenticated: false,
        principal: null,
      };
    });
    await refresh();
  }, [queryClient, refresh]);

  const handleTokenSubmit = useCallback(
    async (e: FormEvent<HTMLFormElement>) => {
      e.preventDefault();
      const trimmed = token.trim();
      if (!trimmed || submitting) return;

      setSubmitting(true);
      setSubmitError("");
      try {
        const res = await api.authLogin(trimmed);
        setToken("");
        setSessionExpired(false);
        setAuthMe((prev) => ({
          ...res,
          providers: Array.isArray(res.providers)
            ? res.providers
            : prev?.providers ?? [],
        }));
        void queryClient.invalidateQueries();
        void refresh();
      } catch (err) {
        setSubmitError(getErrorMessage(err, "登录失败，请检查管理 Token"));
      } finally {
        setSubmitting(false);
      }
    },
    [token, submitting, queryClient, refresh]
  );

  const contextValue = useMemo<AuthContextValue>(
    () => ({
      authMe,
      loading,
      logout,
      refresh,
    }),
    [authMe, loading, logout, refresh]
  );

  if (loading && !authMe) {
    return (
      <AuthContext.Provider value={contextValue}>
        <div className="ax-auth-gate" role="status" aria-live="polite">
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              gap: 14,
              color: "var(--muted)",
              fontSize: 13,
            }}
          >
            <AxonLogo size={36} />
            <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
              <Loader2 size={15} className="spin" />
              <span>正在验证登录态…</span>
            </div>
          </div>
        </div>
      </AuthContext.Provider>
    );
  }

  if (!authMe && loadError) {
    return (
      <AuthContext.Provider value={contextValue}>
        <div className="ax-auth-gate">
          <div className="ax-auth-card">
            <div style={{ display: "flex", flexDirection: "column", alignItems: "center", gap: 10, textAlign: "center" }}>
              <AxonLogo size={40} />
              <h1 style={{ margin: 0, fontSize: 17, fontWeight: 700, color: "var(--text-strong)" }}>
                无法连接 Axon 服务
              </h1>
              <p style={{ margin: 0, fontSize: 13, color: "var(--muted)", lineHeight: 1.5 }}>
                {loadError}
              </p>
            </div>
            <button
              type="button"
              className="ax-btn ax-btn-primary"
              style={{ width: "100%" }}
              onClick={() => {
                setLoading(true);
                void refresh();
              }}
            >
              <RefreshCw size={14} />
              <span>重新检查连接</span>
            </button>
          </div>
        </div>
      </AuthContext.Provider>
    );
  }

  if (authMe && (authMe.auth_mode === "none" || authMe.authenticated)) {
    return <AuthContext.Provider value={contextValue}>{children}</AuthContext.Provider>;
  }

  const providers: AuthProviderInfo[] = authMe?.providers ?? [];
  const interactiveProviders = providers.filter(
    (p): p is AuthProviderInfo & { login_url: string } =>
      Boolean(p.interactive && p.login_url)
  );
  const hasNonInteractiveProvider = providers.some((p) => !p.interactive);
  const showTokenLogin =
    authMe?.auth_mode === "token" ||
    authMe?.auth_mode === "multi" ||
    hasNonInteractiveProvider ||
    interactiveProviders.length === 0;

  return (
    <AuthContext.Provider value={contextValue}>
      <div className="ax-auth-gate">
        <div className="ax-auth-card" role="main" aria-label="Axon 身份认证">
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              textAlign: "center",
              gap: 10,
            }}
          >
            <AxonLogo size={40} />
            <div>
              <h1
                style={{
                  margin: 0,
                  fontSize: 17,
                  fontWeight: 700,
                  color: "var(--text-strong)",
                  letterSpacing: "-0.015em",
                }}
              >
                登录 Axon 个人超级智能体中枢
              </h1>
              <p
                style={{
                  margin: "6px 0 0",
                  fontSize: 12.5,
                  color: "var(--muted)",
                  lineHeight: 1.5,
                }}
              >
                完成身份验证后即可访问工作台、跨节点算力与合规路由控制面
              </p>
            </div>
          </div>

          {sessionExpired && (
            <div
              role="alert"
              style={{
                display: "flex",
                alignItems: "center",
                gap: 8,
                padding: "9px 12px",
                borderRadius: 10,
                background: "var(--amber-banner-bg)",
                border: "1px solid var(--amber-banner-border)",
                color: "var(--amber-banner-title)",
                fontSize: 12.5,
              }}
            >
              <AlertCircle size={15} style={{ flexShrink: 0 }} />
              <span>当前会话登录态已过期，请重新验证身份</span>
            </div>
          )}

          {interactiveProviders.length > 0 && (
            <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              {interactiveProviders.map((provider) => (
                <a
                  key={provider.name}
                  href={buildInteractiveLoginUrl(provider.login_url)}
                  className="ax-btn ax-btn-primary"
                  style={{
                    width: "100%",
                    textDecoration: "none",
                    padding: "10px 14px",
                  }}
                >
                  <LogIn size={15} />
                  <span>{provider.label || `使用 ${provider.name} 登录`}</span>
                </a>
              ))}
            </div>
          )}

          {interactiveProviders.length > 0 && showTokenLogin && (
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: 10,
                color: "var(--muted)",
                fontSize: 11.5,
              }}
            >
              <span style={{ flex: 1, height: 1, background: "var(--border)" }} />
              <span>或使用管理 Token</span>
              <span style={{ flex: 1, height: 1, background: "var(--border)" }} />
            </div>
          )}

          {showTokenLogin && (
            <form
              onSubmit={handleTokenSubmit}
              style={{ display: "flex", flexDirection: "column", gap: 10 }}
            >
              <label
                htmlFor="ax-auth-token-input"
                style={{
                  fontSize: 12,
                  fontWeight: 500,
                  color: "var(--text-secondary)",
                  display: "flex",
                  alignItems: "center",
                  gap: 6,
                }}
              >
                <KeyRound size={13} />
                <span>管理访问 Token</span>
              </label>
              <input
                id="ax-auth-token-input"
                type="password"
                className="ax-input"
                value={token}
                onChange={(e) => {
                  setToken(e.target.value);
                  if (submitError) setSubmitError("");
                }}
                placeholder="输入 Axon 管理 Token…"
                autoComplete="current-password"
                autoFocus={interactiveProviders.length === 0}
                disabled={submitting}
              />

              {submitError && (
                <div
                  role="alert"
                  style={{
                    display: "flex",
                    alignItems: "center",
                    gap: 6,
                    padding: "8px 10px",
                    borderRadius: 9,
                    background: "var(--red-soft)",
                    border: "1px solid rgba(220, 38, 38, 0.28)",
                    color: "var(--red)",
                    fontSize: 12,
                    lineHeight: 1.4,
                  }}
                >
                  <AlertCircle size={14} style={{ flexShrink: 0 }} />
                  <span>{submitError}</span>
                </div>
              )}

              <button
                type="submit"
                className={
                  interactiveProviders.length > 0
                    ? "ax-btn"
                    : "ax-btn ax-btn-primary"
                }
                style={{ width: "100%", padding: "9px 14px" }}
                disabled={submitting || !token.trim()}
              >
                {submitting ? (
                  <>
                    <Loader2 size={14} className="spin" />
                    <span>正在验证…</span>
                  </>
                ) : (
                  <>
                    <ShieldCheck size={15} />
                    <span>使用管理 Token 登录</span>
                  </>
                )}
              </button>
            </form>
          )}
        </div>
      </div>
    </AuthContext.Provider>
  );
}
