import { useCallback, useEffect, useRef, useState } from "react";
import { copyText } from "../utils/clipboard";
import { Terminal as XTerm, type ITheme } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { buildWsUrl } from "../utils/basePath";
import {
  Check,
  Copy,
  Eraser,
  Folder,
  Maximize2,
  Minimize2,
  OctagonX,
  Plus,
  RotateCw,
  TerminalSquare,
  X,
} from "lucide-react";

import { isDarkTheme, type ThemeId } from "./ThemeMenu";
import type { WorkspaceMount } from "../types";

interface Props {
  sessionId: string;
  theme: ThemeId;
  pendingCommand?: string | null;
  onCommandConsumed?: () => void;
  onCopyAttach?: () => void;
  copiedAttach?: boolean;
  onClose: () => void;
}

interface TermTab {
  id: string;
  title: string;
  alive: boolean;
  shell?: string;
  cwd?: string;
}

const LIGHT_TERM_THEME: ITheme = {
  background: "#faf9f5",
  foreground: "#1e2430",
  cursor: "#2563eb",
  cursorAccent: "#ffffff",
  selectionBackground: "rgba(37, 99, 235, 0.2)",
  black: "#1e2430",
  red: "#dc2626",
  green: "#059669",
  yellow: "#b45309",
  blue: "#2563eb",
  magenta: "#7c3aed",
  cyan: "#0284c7",
  white: "#475569",
  brightBlack: "#64748b",
  brightRed: "#dc2626",
  brightGreen: "#047857",
  brightYellow: "#a16207",
  brightBlue: "#1d4ed8",
  brightMagenta: "#6d28d9",
  brightCyan: "#0369a1",
  brightWhite: "#0f172a",
};

const DARK_TERM_THEME: ITheme = {
  background: "#0f1219",
  foreground: "#e6eaf2",
  cursor: "#639bff",
  cursorAccent: "#0f1219",
  selectionBackground: "rgba(99, 155, 255, 0.28)",
  black: "#1f2430",
  red: "#f87171",
  green: "#34d399",
  yellow: "#fbbf24",
  blue: "#60a5fa",
  magenta: "#c084fc",
  cyan: "#38bdf8",
  white: "#e2e8f0",
  brightBlack: "#64748b",
  brightRed: "#fca5a5",
  brightGreen: "#6ee7b7",
  brightYellow: "#fde68a",
  brightBlue: "#93c5fd",
  brightMagenta: "#d8b4fe",
  brightCyan: "#7dd3fc",
  brightWhite: "#ffffff",
};

function buildTermTheme(theme: ThemeId): ITheme {
  if (isDarkTheme(theme)) {
    return {
      ...DARK_TERM_THEME,
      background: theme === "agy-dark" ? "#0d0e11" : "#0f1219",
      cursor: theme === "agy-dark" ? "#f4f4f5" : "#639bff",
    };
  }
  return {
    ...LIGHT_TERM_THEME,
    background: theme === "agy-light" ? "#fafafa" : theme === "mist-light" ? "#f8fafc" : "#faf9f5",
    cursor: theme === "agy-light" ? "#18181b" : "#2563eb",
  };
}

const MAX_TABS = 8;

function nextTabSpec(tabs: TermTab[], mount?: WorkspaceMount): TermTab {
  let n = tabs.length + 1;
  const used = new Set(tabs.map((t) => t.id));
  while (used.has(`term-${n}`)) {
    n++;
  }
  const title = mount
    ? mount.role
      ? `${mount.role} · ${mount.name || "目录"}`
      : mount.name || `终端 ${n}`
    : `终端 ${n}`;
  return {
    id: `term-${n}`,
    title,
    alive: true,
    cwd: mount ? mount.worktree_path || mount.path : undefined,
  };
}

export function TerminalPanel({
  sessionId,
  theme,
  pendingCommand,
  onCommandConsumed,
  onCopyAttach,
  copiedAttach,
  onClose,
}: Props) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<XTerm | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const resizeTimerRef = useRef<number | null>(null);
  const reconnectTimerRef = useRef<number | null>(null);
  const resetNextRef = useRef(false);
  const explicitExitRef = useRef(false);

  const [tabs, setTabs] = useState<TermTab[]>([{ id: "term-1", title: "终端 1", alive: true }]);
  const [activeTermID, setActiveTermID] = useState<string>("term-1");
  const [tabsLoadedSession, setTabsLoadedSession] = useState<string>("");
  const [mounts, setMounts] = useState<WorkspaceMount[]>([]);
  const [mountMenuOpen, setMountMenuOpen] = useState(false);
  const mountMenuRef = useRef<HTMLDivElement | null>(null);

  const [status, setStatus] = useState<"connecting" | "connected" | "reconnecting" | "exited" | "error">("connecting");
  const [cwd, setCwd] = useState("");
  const [shellName, setShellName] = useState("shell");
  const [exitCode, setExitCode] = useState<number | null>(null);
  const [errMsg, setErrMsg] = useState("");
  const [expanded, setExpanded] = useState(false);
  const [copiedCwd, setCopiedCwd] = useState(false);
  const [connectEpoch, setConnectEpoch] = useState(0);

  const [height, setHeight] = useState<number>(() => {
    const saved = Number(localStorage.getItem("axon_terminal_height"));
    if (Number.isFinite(saved) && saved >= 160 && saved <= 640) return saved;
    return 280;
  });

  const sendInput = useCallback((data: string): boolean => {
    const ws = wsRef.current;
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: "input", data }));
      return true;
    }
    return false;
  }, []);

  const sendResize = useCallback(() => {
    const term = termRef.current;
    const fit = fitRef.current;
    if (!term || !fit) return;
    try {
      fit.fit();
    } catch {
      return;
    }
    const ws = wsRef.current;
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
    }
  }, []);

  // Load existing live cloud terminal tabs + session/project mounted directories.
  useEffect(() => {
    let cancelled = false;
    setTabsLoadedSession("");
    setMountMenuOpen(false);
    fetch(`/api/v1/sessions/${encodeURIComponent(sessionId)}/terminal`)
      .then((res) => (res.ok ? res.json() : { terminals: [], mounts: [] }))
      .then((data: {
        terminals?: Array<{ id: string; title?: string; alive: boolean; shell?: string; cwd?: string }>;
        mounts?: WorkspaceMount[];
      }) => {
        if (cancelled) return;
        setMounts(data.mounts ?? []);
        const list = (data.terminals ?? []).map((t, idx) => ({
          id: t.id,
          title: t.title || `终端 ${idx + 1}`,
          alive: Boolean(t.alive),
          shell: t.shell,
          cwd: t.cwd,
        }));
        if (list.length > 0) {
          setTabs(list);
          setActiveTermID(list[0].id);
        } else {
          setTabs([{ id: "term-1", title: "终端 1", alive: true }]);
          setActiveTermID("term-1");
        }
        setTabsLoadedSession(sessionId);
      })
      .catch(() => {
        if (cancelled) return;
        setMounts([]);
        setTabs([{ id: "term-1", title: "终端 1", alive: true }]);
        setActiveTermID("term-1");
        setTabsLoadedSession(sessionId);
      });
    return () => {
      cancelled = true;
    };
  }, [sessionId]);

  useEffect(() => {
    if (!mountMenuOpen) return;
    const onDoc = (e: MouseEvent) => {
      if (mountMenuRef.current && !mountMenuRef.current.contains(e.target as Node)) {
        setMountMenuOpen(false);
      }
    };
    document.addEventListener("mousedown", onDoc);
    return () => document.removeEventListener("mousedown", onDoc);
  }, [mountMenuOpen]);

  // Mount xterm once and wire guaranteed Ctrl+C / Ctrl+D / Ctrl+Z / Cmd+C handling.
  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    const term = new XTerm({
      cursorBlink: true,
      cursorStyle: "bar",
      fontFamily: '"JetBrains Mono", "SF Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
      fontSize: 12.5,
      lineHeight: 1.35,
      scrollback: 5000,
      minimumContrastRatio: 4.5,
      theme: buildTermTheme(theme),
      allowProposedApi: false,
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);

    // Guarantee Ctrl+C / Ctrl+D / Ctrl+Z / Ctrl+L reach the PTY reliably on macOS,
    // Chrome, WebView, and even when Chinese IME (简体拼音) is active.
    term.attachCustomKeyEventHandler((ev: KeyboardEvent) => {
      // Allow Cmd+C / Ctrl+Shift+C to copy when text is selected.
      if (
        ev.type === "keydown" &&
        ((ev.metaKey && !ev.ctrlKey && !ev.altKey && ev.code === "KeyC") ||
          (ev.ctrlKey && ev.shiftKey && !ev.metaKey && !ev.altKey && ev.code === "KeyC"))
      ) {
        if (term.hasSelection()) {
          void copyText(term.getSelection());
          ev.preventDefault();
          return false;
        }
        return false;
      }

      // Allow Cmd+V native paste into xterm.
      if (ev.metaKey && !ev.ctrlKey && !ev.altKey && ev.code === "KeyV") {
        return true;
      }

      // Direct PTY control sequences (bypassing IME / browser interception).
      if (ev.ctrlKey && !ev.metaKey && !ev.altKey && !ev.shiftKey) {
        let ctrlSeq = "";
        if (ev.code === "KeyC" || ev.key === "c" || ev.key === "C") {
          ctrlSeq = "\x03"; // ETX -> SIGINT
        } else if (ev.code === "KeyD" || ev.key === "d" || ev.key === "D") {
          ctrlSeq = "\x04"; // EOT -> EOF
        } else if (ev.code === "KeyZ" || ev.key === "z" || ev.key === "Z") {
          ctrlSeq = "\x1a"; // SUB -> SIGTSTP
        } else if (ev.code === "KeyL" || ev.key === "l" || ev.key === "L") {
          ctrlSeq = "\x0c"; // FF -> clear screen
        }
        if (ctrlSeq) {
          if (ev.type === "keydown") {
            ev.preventDefault();
            ev.stopPropagation();
            if (!sendInput(ctrlSeq)) {
              // If socket dropped while idle, reconnect right away.
              setConnectEpoch((n) => n + 1);
            }
          }
          return false;
        }
      }

      return true;
    });

    termRef.current = term;
    fitRef.current = fit;

    const dataDisp = term.onData((data) => {
      if (!sendInput(data)) {
        setConnectEpoch((n) => n + 1);
      }
    });

    const ro = new ResizeObserver(() => {
      if (resizeTimerRef.current) window.clearTimeout(resizeTimerRef.current);
      resizeTimerRef.current = window.setTimeout(() => {
        sendResize();
      }, 45);
    });
    ro.observe(el);

    window.setTimeout(() => {
      sendResize();
      term.focus();
    }, 30);

    return () => {
      if (resizeTimerRef.current) window.clearTimeout(resizeTimerRef.current);
      ro.disconnect();
      dataDisp.dispose();
      term.dispose();
      termRef.current = null;
      fitRef.current = null;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    if (termRef.current) {
      termRef.current.options.theme = buildTermTheme(theme);
    }
  }, [theme]);

  useEffect(() => {
    const t = window.setTimeout(() => sendResize(), 40);
    return () => window.clearTimeout(t);
  }, [height, expanded, sendResize]);

  // Connect WebSocket for the active (sessionId, activeTermID) PTY.
  useEffect(() => {
    if (tabsLoadedSession !== sessionId) return;
    const term = termRef.current;
    const fit = fitRef.current;
    if (!term || !fit || !activeTermID) return;

    if (reconnectTimerRef.current) {
      window.clearTimeout(reconnectTimerRef.current);
      reconnectTimerRef.current = null;
    }

    try {
      fit.fit();
    } catch {
      // ignore initial fit error
    }

    let disposed = false;
    explicitExitRef.current = false;
    term.reset();
    setStatus("connecting");
    setExitCode(null);
    setErrMsg("");

    const activeTab = tabs.find((t) => t.id === activeTermID);
    const params = new URLSearchParams({
      term_id: activeTermID,
      title: activeTab?.title || activeTermID,
      cols: String(term.cols || 100),
      rows: String(term.rows || 24),
    });
    if (activeTab?.cwd) {
      params.set("cwd", activeTab.cwd);
    }
    if (resetNextRef.current) {
      params.set("reset", "1");
      resetNextRef.current = false;
    }

    const url = buildWsUrl(
      `/api/v1/sessions/${encodeURIComponent(sessionId)}/terminal/ws?${params.toString()}`
    );

    const ws = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    wsRef.current = ws;

    ws.onmessage = (ev) => {
      if (disposed) return;
      if (ev.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(ev.data));
        return;
      }
      if (typeof ev.data === "string") {
        try {
          const msg = JSON.parse(ev.data) as {
            type?: string;
            term_id?: string;
            title?: string;
            cwd?: string;
            shell?: string;
            code?: number;
            message?: string;
          };
          if (msg.type === "ready") {
            setStatus("connected");
            if (msg.cwd) setCwd(msg.cwd);
            if (msg.shell) setShellName(msg.shell);
            setTabs((prev) =>
              prev.map((t) =>
                t.id === activeTermID
                  ? { ...t, alive: true, shell: msg.shell || t.shell, title: msg.title || t.title }
                  : t
              )
            );
            sendResize();
            term.focus();
          } else if (msg.type === "exit") {
            explicitExitRef.current = true;
            setStatus("exited");
            setExitCode(typeof msg.code === "number" ? msg.code : 0);
            setTabs((prev) => prev.map((t) => (t.id === activeTermID ? { ...t, alive: false } : t)));
            term.writeln(
              `\r\n\x1b[90m[终端进程已退出，退出码 ${msg.code ?? 0}，点击右上角「重启」可重新启动 Shell]\x1b[0m`
            );
          } else if (msg.type === "error") {
            explicitExitRef.current = true;
            setStatus("error");
            setErrMsg(msg.message || "终端启动失败");
            term.writeln(`\r\n\x1b[31m[错误] ${msg.message || "终端启动失败"}\x1b[0m`);
          }
        } catch {
          // ignore non-JSON frame
        }
      }
    };

    ws.onerror = () => {
      if (disposed) return;
      setErrMsg("连接断开，正在重连...");
    };

    ws.onclose = () => {
      if (disposed) return;
      if (explicitExitRef.current) return;
      // Unexpected transport drop (e.g. daemon restart / tab sleep): auto-reconnect cleanly.
      setStatus("reconnecting");
      reconnectTimerRef.current = window.setTimeout(() => {
        if (!disposed) {
          setConnectEpoch((n) => n + 1);
        }
      }, 1000);
    };

    const keepalive = window.setInterval(() => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: "ping" }));
      }
    }, 25000);

    const onVisibility = () => {
      if (!document.hidden && !disposed && !explicitExitRef.current) {
        if (!wsRef.current || wsRef.current.readyState !== WebSocket.OPEN) {
          setConnectEpoch((n) => n + 1);
        }
      }
    };
    document.addEventListener("visibilitychange", onVisibility);

    return () => {
      disposed = true;
      document.removeEventListener("visibilitychange", onVisibility);
      window.clearInterval(keepalive);
      if (reconnectTimerRef.current) {
        window.clearTimeout(reconnectTimerRef.current);
        reconnectTimerRef.current = null;
      }
      if (wsRef.current === ws) {
        wsRef.current = null;
      }
      ws.close();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, activeTermID, tabsLoadedSession, connectEpoch, sendResize]);

  // Execute queued one-click command once connected.
  useEffect(() => {
    if (!pendingCommand || status !== "connected") return;
    const clean = pendingCommand.trim();
    if (clean && sendInput(`${clean}\n`)) {
      termRef.current?.focus();
    }
    onCommandConsumed?.();
  }, [pendingCommand, status, sendInput, onCommandConsumed]);

  const startResizeDrag = (e: React.MouseEvent) => {
    e.preventDefault();
    setExpanded(false);
    const startY = e.clientY;
    const startH = height;

    const onMove = (ev: MouseEvent) => {
      const delta = startY - ev.clientY;
      const next = Math.max(160, Math.min(Math.floor(window.innerHeight * 0.72), startH + delta));
      setHeight(next);
    };
    const onUp = (ev: MouseEvent) => {
      const delta = startY - ev.clientY;
      const next = Math.max(160, Math.min(Math.floor(window.innerHeight * 0.72), startH + delta));
      localStorage.setItem("axon_terminal_height", String(next));
      window.removeEventListener("mousemove", onMove);
      window.removeEventListener("mouseup", onUp);
      sendResize();
    };
    window.addEventListener("mousemove", onMove);
    window.addEventListener("mouseup", onUp);
  };

  const handleAddTab = (mount?: WorkspaceMount) => {
    if (tabs.length >= MAX_TABS) return;
    const created = nextTabSpec(tabs, mount);
    setTabs((prev) => [...prev, created]);
    setActiveTermID(created.id);
    setMountMenuOpen(false);
  };

  const handleCloseTab = (termID: string, e: React.MouseEvent) => {
    e.stopPropagation();
    void fetch(`/api/v1/sessions/${encodeURIComponent(sessionId)}/terminal?term_id=${encodeURIComponent(termID)}`, {
      method: "DELETE",
    });
    setTabs((prev) => {
      const remaining = prev.filter((t) => t.id !== termID);
      if (remaining.length === 0) {
        onClose();
        return [{ id: "term-1", title: "终端 1", alive: true }];
      }
      if (activeTermID === termID) {
        setActiveTermID(remaining[remaining.length - 1].id);
      }
      return remaining;
    });
  };

  const handleSendCtrlC = () => {
    if (!sendInput("\x03")) {
      setConnectEpoch((n) => n + 1);
    }
    termRef.current?.focus();
  };

  const handleRestart = () => {
    resetNextRef.current = true;
    setConnectEpoch((n) => n + 1);
  };

  const handleClear = () => {
    termRef.current?.clear();
    termRef.current?.focus();
  };

  const handleCopyCwd = () => {
    if (!cwd) return;
    void copyText(cwd);
    setCopiedCwd(true);
    window.setTimeout(() => setCopiedCwd(false), 1400);
  };

  return (
    <section
      className={`term-dock ${expanded ? "is-expanded" : ""}`}
      style={expanded ? undefined : { height }}
      aria-label="系统终端"
    >
      <div
        className="term-resizer"
        onMouseDown={startResizeDrag}
        title="上下拖拽调整终端高度"
      />
      <div className="term-header">
        <div className="term-header-left">
          <div className="term-tabs" role="tablist" aria-label="终端标签页">
            {tabs.map((tab) => {
              const active = tab.id === activeTermID;
              const tabDotClass = active
                ? status
                : tab.alive
                ? "connected"
                : "exited";
              return (
                <div
                  key={tab.id}
                  role="tab"
                  aria-selected={active}
                  tabIndex={0}
                  className={`term-tab ${active ? "active" : ""}`}
                  onClick={() => setActiveTermID(tab.id)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      setActiveTermID(tab.id);
                    }
                  }}
                  title={`${tab.title}${tab.shell ? ` · ${tab.shell}` : ""}`}
                >
                  <TerminalSquare size={12} className="term-tab-icon" />
                  <span className={`term-status-dot ${tabDotClass}`} />
                  <span className="term-tab-label">{tab.title}</span>
                  <button
                    type="button"
                    className="term-tab-close"
                    onClick={(e) => handleCloseTab(tab.id, e)}
                    title={`关闭并结束 ${tab.title}`}
                    aria-label={`关闭 ${tab.title}`}
                  >
                    <X size={11} />
                  </button>
                </div>
              );
            })}
            {tabs.length < MAX_TABS && (
              mounts.length > 1 ? (
                <div className="term-mount-wrap" ref={mountMenuRef}>
                  <button
                    type="button"
                    className={`term-tab-add ${mountMenuOpen ? "open" : ""}`}
                    onClick={() => setMountMenuOpen((v) => !v)}
                    title="选择挂载目录新建终端标签页"
                    aria-label="选择目录新建终端"
                  >
                    <Plus size={13} />
                  </button>
                  {mountMenuOpen && (
                    <div className="term-mount-popover" role="menu">
                      <div className="term-mount-head">选择目录打开新终端</div>
                      {mounts.map((m) => (
                        <button
                          key={m.path}
                          type="button"
                          className="term-mount-opt"
                          onClick={() => handleAddTab(m)}
                        >
                          <Folder size={12} />
                          <span className="term-mount-opt-text">
                            <strong>
                              {m.name || m.path}
                              {m.role ? ` · ${m.role}` : ""}
                              {m.primary ? " (主)" : ""}
                            </strong>
                            <span>{m.worktree_path || m.path}</span>
                          </span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              ) : (
                <button
                  type="button"
                  className="term-tab-add"
                  onClick={() => handleAddTab()}
                  title="新建终端标签页"
                  aria-label="新建终端"
                >
                  <Plus size={13} />
                </button>
              )
            )}
          </div>

          <span className="term-status-text">
            {status === "connected"
              ? shellName
              : status === "reconnecting"
              ? "重连中..."
              : status === "connecting"
              ? "连接中..."
              : status === "error"
              ? errMsg || "连接异常"
              : `已退出${exitCode !== null ? ` (${exitCode})` : ""}`}
          </span>

          {cwd && (
            <button
              type="button"
              className="term-cwd-btn"
              onClick={handleCopyCwd}
              title={`当前目录：${cwd}（点击复制）`}
            >
              <span>{cwd}</span>
              {copiedCwd ? <Check size={10} /> : <Copy size={10} className="term-cwd-copy" />}
            </button>
          )}
        </div>

        <div className="term-header-actions">
          <button
            type="button"
            className="btn ghost xs"
            onClick={handleSendCtrlC}
            title="发送 Ctrl+C (SIGINT) 中断当前运行命令"
          >
            <OctagonX size={12} />
            <span>^C 中断</span>
          </button>
          {onCopyAttach && (
            <button
              type="button"
              className="btn ghost xs"
              onClick={onCopyAttach}
              title="复制本机终端接管当前 Agent 会话的命令（axon attach）"
            >
              {copiedAttach ? <Check size={12} /> : <Copy size={12} />}
              <span>{copiedAttach ? "已复制" : "CLI 接管"}</span>
            </button>
          )}
          <button
            type="button"
            className="icon-btn"
            onClick={handleClear}
            title="清屏"
            aria-label="清屏"
          >
            <Eraser size={13} />
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={handleRestart}
            title="重启当前终端 Shell 进程"
            aria-label="重启终端"
          >
            <RotateCw size={13} />
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={() => setExpanded((v) => !v)}
            title={expanded ? "还原终端高度" : "最大化终端面板"}
            aria-label={expanded ? "还原终端高度" : "最大化终端面板"}
          >
            {expanded ? <Minimize2 size={13} /> : <Maximize2 size={13} />}
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={onClose}
            title="收起终端面板（后台保持所有 Shell 运行，Ctrl+` 可随时重新打开）"
            aria-label="收起终端"
          >
            <X size={14} />
          </button>
        </div>
      </div>

      <div
        className="term-canvas-wrap"
        onClick={() => termRef.current?.focus()}
      >
        <div ref={containerRef} className="term-canvas" />
      </div>
    </section>
  );
}
