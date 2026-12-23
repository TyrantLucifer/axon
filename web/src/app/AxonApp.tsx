import {
  Component,
  useCallback,
  useEffect,
  type ErrorInfo,
  type ReactNode,
} from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Route, Router, Switch, useLocation } from "wouter";
import { AlertTriangle, RefreshCw, RotateCcw } from "lucide-react";
import "../styles.css";
import "../design/v1.css";
import "../design/overhaul.css";
import { applyDocumentTheme } from "../components/ThemeMenu";
import { GuideView } from "../features/guide/GuideView";
import { InboxView } from "../features/inbox/InboxView";
import { MemoryView } from "../features/memory/MemoryView";
import { SettingsView } from "../features/settings/SettingsView";
import { TodosView } from "../features/todos/TodosView";
import { WorkspaceView } from "../features/workspace/WorkspaceView";
import { useUIStore, type SettingsSection } from "../stores/uiStore";
import { getBasePath } from "../utils/basePath";
import { isChunkLoadError, recoverFromChunkError } from "../utils/chunkRecovery";
import { AppShell } from "./AppShell";
import { AuthGate } from "./AuthGate";

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 15_000,
      refetchOnWindowFocus: false,
      retry: 1,
    },
  },
});

export interface ErrorBoundaryProps {
  children: ReactNode;
  resetKey?: string;
}

interface ErrorBoundaryState {
  error: Error | null;
}

export class ErrorBoundary extends Component<
  ErrorBoundaryProps,
  ErrorBoundaryState
> {
  state: ErrorBoundaryState = { error: null };

  static getDerivedStateFromError(error: Error): ErrorBoundaryState {
    return { error };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error("[Axon] Unhandled UI error:", error, info.componentStack);
    if (isChunkLoadError(error)) {
      recoverFromChunkError();
    }
  }

  componentDidUpdate(prevProps: ErrorBoundaryProps): void {
    if (this.state.error && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ error: null });
    }
  }

  private handleReset = () => {
    if (isChunkLoadError(this.state.error)) {
      window.location.reload();
      return;
    }
    this.setState({ error: null });
  };

  render(): ReactNode {
    if (!this.state.error) {
      return this.props.children;
    }

    const chunkError = isChunkLoadError(this.state.error);

    return (
      <div
        className="ax-page"
        style={{
          alignItems: "center",
          justifyContent: "center",
          padding: 24,
        }}
        role="alert"
      >
        <div
          className="ax-card"
          style={{
            width: "100%",
            maxWidth: 460,
            display: "flex",
            flexDirection: "column",
            gap: 14,
          }}
        >
          <div
            className="ax-card-title"
            style={{ color: chunkError ? "var(--amber)" : "var(--red)" }}
          >
            {chunkError ? <RefreshCw size={18} /> : <AlertTriangle size={18} />}
            <span>{chunkError ? "页面版本已更新" : "页面渲染出现异常"}</span>
          </div>
          <p className="ax-card-desc" style={{ margin: 0 }}>
            {chunkError
              ? "检测到 Axon 服务端已完成升级，当前标签页引用的旧版前端资源已失效。刷新页面即可加载最新版本并恢复操作。"
              : "当前视图捕获到一个未处理的前端运行时错误，已自动隔离以避免整站白屏。你可以重试恢复该视图或切换至其他功能区。"}
          </p>
          <pre
            className="ax-mono"
            style={{
              margin: 0,
              padding: "10px 12px",
              borderRadius: 9,
              background: "var(--surface-elev)",
              border: "1px solid var(--border)",
              color: "var(--text-secondary)",
              fontSize: 12,
              overflowX: "auto",
              whiteSpace: "pre-wrap",
              wordBreak: "break-word",
            }}
          >
            {this.state.error.message || String(this.state.error)}
          </pre>
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            {chunkError ? (
              <button
                type="button"
                className="ax-btn ax-btn-primary"
                onClick={() => window.location.reload()}
              >
                <RefreshCw size={14} />
                <span>立即刷新页面</span>
              </button>
            ) : (
              <>
                <button
                  type="button"
                  className="ax-btn ax-btn-primary"
                  onClick={this.handleReset}
                >
                  <RotateCcw size={14} />
                  <span>重试当前视图</span>
                </button>
                <button
                  type="button"
                  className="ax-btn"
                  onClick={() => window.location.reload()}
                >
                  <RefreshCw size={14} />
                  <span>刷新页面</span>
                </button>
              </>
            )}
          </div>
        </div>
      </div>
    );
  }
}

function AxonRoutes() {
  const [location, setLocation] = useLocation();
  const setSelectedSessionId = useUIStore((s) => s.setSelectedSessionId);
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);

  const openSession = useCallback(
    (sessionId: string) => {
      setSelectedSessionId(sessionId);
      setLocation("/");
    },
    [setSelectedSessionId, setLocation]
  );

  const openSettings = useCallback(
    (sec?: SettingsSection) => {
      if (sec) setSettingsSection(sec);
      setLocation("/settings");
    },
    [setSettingsSection, setLocation]
  );

  const openWorkspace = useCallback(() => {
    setLocation("/");
  }, [setLocation]);

  return (
    <AppShell onOpenSession={openSession}>
      <ErrorBoundary resetKey={location}>
        <Switch>
          <Route path="/">
            {() => <WorkspaceView onOpenSettings={openSettings} />}
          </Route>
          <Route path="/inbox">
            {() => <InboxView onOpenSession={openSession} />}
          </Route>
          <Route path="/todos">
            {() => <TodosView onOpenSession={openSession} />}
          </Route>
          <Route path="/memory">
            {() => <MemoryView onOpenSession={openSession} />}
          </Route>
          <Route path="/settings">
            {() => (
              <SettingsView
                onOpenSession={openSession}
                onOpenWorkspace={openWorkspace}
              />
            )}
          </Route>
          <Route path="/guide">
            {() => <GuideView onOpenSettings={openSettings} />}
          </Route>
          <Route>
            {() => <WorkspaceView onOpenSettings={openSettings} />}
          </Route>
        </Switch>
      </ErrorBoundary>
    </AppShell>
  );
}

export function AxonApp() {
  const theme = useUIStore((s) => s.theme);

  useEffect(() => {
    applyDocumentTheme(theme);
  }, [theme]);

  return (
    <QueryClientProvider client={queryClient}>
      <Router base={getBasePath()}>
        <AuthGate>
          <AxonRoutes />
        </AuthGate>
      </Router>
    </QueryClientProvider>
  );
}

export default AxonApp;
