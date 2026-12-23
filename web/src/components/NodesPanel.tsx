import { useCallback, useEffect, useRef, useState } from "react";
import { Terminal as XTerm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import {
  Activity,
  Check,
  CheckCircle2,
  Copy,
  Cpu,
  Folder,
  KeyRound,
  Laptop,
  Loader2,
  MessageSquarePlus,
  Plus,
  RefreshCw,
  Server,
  TerminalSquare,
  Trash2,
  Wifi,
  WifiOff,
  X,
} from "lucide-react";
import { copyText } from "../utils/clipboard";
import { isDarkTheme, type ThemeId } from "./ThemeMenu";
import { buildWsUrl, getBasePath } from "../utils/basePath";
import {
  buildNodeJoinCommand,
  formatNodeTokenPreview,
  resolveCopyableNodeToken,
} from "../utils/nodeTokens";
import type { NodeInfo, NodeToken } from "../types";

interface Props {
  theme: ThemeId;
  onStartRemoteSession: (node: NodeInfo, workdir?: string) => void;
  onNodesChanged?: (nodes: NodeInfo[]) => void;
}

function formatStamp(iso?: string): string {
  if (!iso) return "从未";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function RemoteTerminalModal({
  node,
  theme,
  onClose,
}: {
  node: NodeInfo;
  theme: ThemeId;
  onClose: () => void;
}) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const [status, setStatus] = useState<"connecting" | "connected" | "closed">("connecting");

  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;

    const dark = isDarkTheme(theme);
    const term = new XTerm({
      cursorBlink: true,
      fontSize: 13,
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
      theme: dark
        ? { background: "#0d1117", foreground: "#e6edf3", cursor: "#58a6ff" }
        : { background: "#ffffff", foreground: "#1f2328", cursor: "#2563eb" },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);
    fit.fit();

    const params = new URLSearchParams({
      cols: String(term.cols || 120),
      rows: String(term.rows || 32),
    });
    if (node.default_workdir) {
      params.set("workdir", node.default_workdir);
    }
    const ws = new WebSocket(
      buildWsUrl(`/api/v1/nodes/${encodeURIComponent(node.id)}/pty?${params.toString()}`)
    );
    ws.binaryType = "arraybuffer";

    ws.onopen = () => {
      setStatus("connected");
      fit.fit();
      ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
      term.focus();
    };
    ws.onmessage = (ev) => {
      if (ev.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(ev.data));
      } else if (typeof ev.data === "string") {
        term.write(ev.data);
      }
    };
    ws.onclose = () => {
      setStatus("closed");
      term.writeln("\r\n\x1b[90m[yamux 远端终端连接已关闭]\x1b[0m");
    };

    const dataSub = term.onData((data) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: "input", data }));
      }
    });

    const onResize = () => {
      fit.fit();
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
      }
    };
    window.addEventListener("resize", onResize);

    return () => {
      window.removeEventListener("resize", onResize);
      dataSub.dispose();
      try {
        ws.close();
      } catch {
        // ignore
      }
      term.dispose();
    };
  }, [node.id, node.default_workdir, theme]);

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal-card remote-pty-modal" onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div className="remote-pty-title">
            <TerminalSquare size={15} />
            <strong>远端终端 · {node.name}</strong>
            <span className={`node-status-pill ${status === "connected" ? "online" : "offline"}`}>
              {status === "connected" ? "yamux 已连接" : status === "connecting" ? "连接中..." : "已断开"}
            </span>
          </div>
          <button type="button" className="icon-btn xs" onClick={onClose}>
            <X size={15} />
          </button>
        </div>
        <div className="remote-pty-viewport" ref={hostRef} />
      </div>
    </div>
  );
}

export function NodesPanel({ theme, onStartRemoteSession, onNodesChanged }: Props) {
  const [nodes, setNodes] = useState<NodeInfo[]>([]);
  const [tokens, setTokens] = useState<NodeToken[]>([]);
  const [loading, setLoading] = useState(true);
  const [tokenName, setTokenName] = useState("");
  const [creatingToken, setCreatingToken] = useState(false);
  const [reissuingId, setReissuingId] = useState("");
  const [latestToken, setLatestToken] = useState<NodeToken | null>(null);
  const [revealedTokens, setRevealedTokens] = useState<Record<string, string>>({});
  const [joinDaemon, setJoinDaemon] = useState(true);
  const [joinAutoAdopt, setJoinAutoAdopt] = useState(true);
  const [pingingId, setPingingId] = useState("");
  const [syncingId, setSyncingId] = useState("");
  const [copiedKey, setCopiedKey] = useState("");
  const [ptyNode, setPtyNode] = useState<NodeInfo | null>(null);
  const [toast, setToast] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const onNodesChangedRef = useRef(onNodesChanged);
  onNodesChangedRef.current = onNodesChanged;

  const notify = (msg: string) => {
    setErrorMsg("");
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 4500);
  };

  const loadAll = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    try {
      const [nRes, tRes] = await Promise.all([
        fetch("/api/v1/nodes"),
        fetch("/api/v1/nodes/tokens"),
      ]);
      if (nRes.ok) {
        const d = (await nRes.json()) as { nodes?: NodeInfo[] };
        const list = d.nodes ?? [];
        setNodes(list);
        onNodesChangedRef.current?.(list);
      }
      if (tRes.ok) {
        const d = (await tRes.json()) as { tokens?: NodeToken[] };
        setTokens(d.tokens ?? []);
      }
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  const anySyncing = nodes.some(
    (n) => n.sync_status?.phase === "scanning" || n.sync_status?.phase === "uploading",
  );

  useEffect(() => {
    void loadAll(false);
    const intervalMs = anySyncing ? 2500 : 8000;
    const id = window.setInterval(() => {
      if (!document.hidden) void loadAll(true);
    }, intervalMs);
    return () => window.clearInterval(id);
  }, [loadAll, anySyncing]);

  const basePath = getBasePath();
  const serverOrigin = `${window.location.origin}${basePath}`;

  const buildJoinCmd = (name: string, secretToken: string) =>
    buildNodeJoinCommand({
      serverOrigin,
      token: secretToken,
      name,
      daemon: joinDaemon,
      autoAdopt: joinAutoAdopt,
    });

  const handleCopy = async (key: string, text: string) => {
    await copyText(text);
    setCopiedKey(key);
    window.setTimeout(() => setCopiedKey((cur) => (cur === key ? "" : cur)), 2000);
  };

  const issueToken = async (label: string, reissuedFromId?: string) => {
    const trimmed = label.trim() || "我的 MacBook";
    if (reissuedFromId) {
      setReissuingId(reissuedFromId);
    } else {
      setCreatingToken(true);
    }
    setErrorMsg("");
    try {
      const res = await fetch("/api/v1/nodes/tokens", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: trimmed }),
      });
      const data = (await res.json().catch(() => ({}))) as NodeToken & { error?: string };
      if (!res.ok) {
        setErrorMsg(data.error || `生成令牌失败 (HTTP ${res.status})`);
        return;
      }
      setLatestToken(data);
      if (data.id && data.token) {
        setRevealedTokens((prev) => ({ ...prev, [data.id]: data.token }));
      }
      if (!reissuedFromId) {
        setTokenName("");
      }
      notify(
        reissuedFromId
          ? `已为「${data.name}」生成新接入令牌，请立即复制上方完整命令（原令牌仍有效，确认迁移完成后可按需吊销）`
          : `已生成接入令牌「${data.name}」，请立即复制下方完整命令（离开页面后明文不再展示）`
      );
      await loadAll(true);
    } finally {
      if (reissuedFromId) {
        setReissuingId("");
      } else {
        setCreatingToken(false);
      }
    }
  };

  const handleCreateToken = async () => {
    await issueToken(tokenName);
  };

  const handleReissueToken = async (tok: NodeToken) => {
    await issueToken(tok.name, tok.id);
  };

  const handleDeleteToken = async (tok: NodeToken) => {
    const res = await fetch(`/api/v1/nodes/tokens/${encodeURIComponent(tok.id)}`, {
      method: "DELETE",
    });
    if (res.ok) {
      if (latestToken?.id === tok.id) setLatestToken(null);
      setRevealedTokens((prev) => {
        if (!(tok.id in prev)) return prev;
        const next = { ...prev };
        delete next[tok.id];
        return next;
      });
      notify(`已吊销令牌「${tok.name}」`);
      await loadAll(true);
    }
  };

  const handlePing = async (n: NodeInfo) => {
    setPingingId(n.id);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/nodes/${encodeURIComponent(n.id)}/ping`, {
        method: "POST",
      });
      const data = (await res.json().catch(() => ({}))) as {
        latency_ms?: number;
        error?: string;
      };
      if (!res.ok) {
        setErrorMsg(data.error || `节点 ${n.name} 不可达`);
        return;
      }
      notify(`节点「${n.name}」yamux 隧道延迟：${data.latency_ms ?? 1} ms`);
      await loadAll(true);
    } finally {
      setPingingId("");
    }
  };

  const handleTriggerNodeSync = async (n: NodeInfo, force: boolean) => {
    setSyncingId(n.id);
    setErrorMsg("");
    try {
      const res = await fetch(`/api/v1/nodes/${encodeURIComponent(n.id)}/sync`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ force }),
      });
      const data = (await res.json().catch(() => ({}))) as { error?: string };
      if (!res.ok) {
        setErrorMsg(data.error || `触发节点「${n.name}」同步失败 (HTTP ${res.status})`);
        return;
      }
      notify(
        force
          ? `已向「${n.name}」下发强制全量重传指令，将重新扫描并自动认领打标全部历史会话`
          : `已向「${n.name}」下发立即同步指令`
      );
      await loadAll(true);
    } finally {
      setSyncingId("");
    }
  };

  const handleDeleteNode = async (n: NodeInfo) => {
    if (!window.confirm(`确认移除节点「${n.name}」并断开其 yamux 隧道？`)) return;
    const res = await fetch(`/api/v1/nodes/${encodeURIComponent(n.id)}`, {
      method: "DELETE",
    });
    if (res.ok) {
      notify(`已移除节点「${n.name}」`);
      await loadAll(true);
    }
  };

  const onlineCount = nodes.filter((n) => n.status === "online").length;

  return (
    <div className="page-scroll">
      <div className="page-container">
        <header className="feishu-header">
          <div>
            <h2>跨机节点网格（yamux 反向隧道）</h2>
            <p>
              在 Mac、内网开发机或 GPU 机器运行一条 <code>axon node join</code>，通过单条 WebSocket +{" "}
              <code>yamux</code> 多路复用反向隧道接入，无需公网 IP 即可统一跑 Agent、浏览目录、开远程终端，并每 60 秒自动增量同步该机全部本地 Agent 会话上云。
            </p>
          </div>
          <button
            type="button"
            className="btn ghost sm"
            onClick={() => void loadAll(false)}
          >
            <RefreshCw size={13} className={loading ? "spin" : ""} />
            <span>刷新状态</span>
          </button>
        </header>

        {(toast || errorMsg) && (
          <div className="engines-banners">
            {toast && (
              <div className="feishu-toast">
                <CheckCircle2 size={14} />
                <span>{toast}</span>
              </div>
            )}
            {errorMsg && <div className="engines-error">{errorMsg}</div>}
          </div>
        )}

        <section className="engines-summary-grid">
          <div className="engines-stat-card">
            <span className="engines-stat-label">在线节点</span>
            <strong className="engines-stat-val accent">
              {onlineCount} / {nodes.length}
            </strong>
            <span className="engines-stat-sub">本机 + 远端反连节点</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">传输协议</span>
            <strong className="engines-stat-val sm mono">WS + yamux</strong>
            <span className="engines-stat-sub">单连接多路复用 + 20s 心跳保活</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">有效接入令牌</span>
            <strong className="engines-stat-val">{tokens.length}</strong>
            <span className="engines-stat-sub">支持随时吊销与多机复用</span>
          </div>
          <div className="engines-stat-card">
            <span className="engines-stat-label">控制面入口</span>
            <strong className="engines-stat-val mono">{`${window.location.host}${basePath}`}</strong>
            <span className="engines-stat-sub">复用 7788 端口，零额外防火墙</span>
          </div>
        </section>

        {/* Generate Join Token & Copy Command Card */}
        <section className="utility-card">
          <div className="utility-card-head">
            <div className="utility-card-title-wrap">
              <div className="utility-icon-box">
                <KeyRound size={16} />
              </div>
              <div>
                <h3>接入新机器（生成 Join 命令）</h3>
                <p>
                  为你的 MacBook、另一台开发机或 GPU 机生成接入令牌，在目标机执行一条命令即可上线（断网自动重连，默认开启每 60 秒后台增量同步本地 Claude/Codex/Gemini/Agy/Pi/DeepSeek 会话）。
                </p>
              </div>
            </div>
          </div>

          <div className="nodes-token-create-row">
            <input
              className="input"
              placeholder="输入机器名称，例如：我的 MacBook Pro / GPU-A100"
              value={tokenName}
              onChange={(e) => setTokenName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  void handleCreateToken();
                }
              }}
            />
            <button
              type="button"
              className="btn primary sm"
              disabled={creatingToken}
              onClick={() => void handleCreateToken()}
            >
              {creatingToken ? <Loader2 size={13} className="spin" /> : <Plus size={13} />}
              <span>生成接入指令</span>
            </button>
          </div>

          <label className="switch-row" style={{ marginTop: 8 }}>
            <input
              type="checkbox"
              checked={joinDaemon}
              onChange={(e) => setJoinDaemon(e.target.checked)}
            />
            <span>
              <strong>后台守护进程常驻运行（<code>-d</code>）</strong>，不阻塞终端、关闭窗口不断连（可用 <code>axon node status</code> / <code>axon node logs -f</code> / <code>axon node stop</code> 管理）
            </span>
          </label>

          <label className="switch-row" style={{ marginTop: 6 }}>
            <input
              type="checkbox"
              checked={joinAutoAdopt}
              onChange={(e) => setJoinAutoAdopt(e.target.checked)}
            />
            <span>
              同步本地会话时自动认领并打标分类（推荐默认开启；服务端已默认自动认领，附带 <code>--auto-adopt</code>）
            </span>
          </label>

          {latestToken && (
            <div className="node-join-cmd-box">
              <div className="node-join-cmd-head">
                <span>在目标机器终端运行：</span>
                <button
                  type="button"
                  className="btn ghost xs"
                  onClick={() =>
                    void handleCopy("latest", buildJoinCmd(latestToken.name, latestToken.token))
                  }
                >
                  {copiedKey === "latest" ? <Check size={12} /> : <Copy size={12} />}
                  <span>{copiedKey === "latest" ? "已复制" : "复制命令"}</span>
                </button>
              </div>
              <pre className="node-join-cmd-pre">
                {buildJoinCmd(latestToken.name, latestToken.token)}
              </pre>
              <div className="node-join-cmd-note">
                明文令牌仅在本次创建时展示一次（服务端仅保存 SHA-256 哈希），离开或刷新页面后无法再次复制。
              </div>
            </div>
          )}

          {tokens.length > 0 && (
            <div className="node-tokens-list">
              {tokens.map((tok) => {
                const copyableSecret = resolveCopyableNodeToken(tok, revealedTokens);
                return (
                  <div key={tok.id} className="node-token-row">
                    <div className="node-token-meta">
                      <strong>{tok.name}</strong>
                      <code
                        className="node-token-secret"
                        title={
                          copyableSecret
                            ? "本次会话刚生成的令牌，可复制完整接入命令"
                            : "服务端仅保存 SHA-256 哈希指纹，历史令牌无法恢复明文"
                        }
                      >
                        {formatNodeTokenPreview(copyableSecret ?? tok.token)}
                      </code>
                      {!copyableSecret && (
                        <span
                          className="node-token-hash-hint"
                          title="出于安全考虑，服务端仅保存 SHA-256 哈希，历史令牌无法再次复制明文；如需在变更地址或新机器上运行，请点击右侧「生成新命令」"
                        >
                          仅存哈希
                        </span>
                      )}
                      <span className="node-token-time">
                        创建 {formatStamp(tok.created_at)}
                        {tok.last_used_at ? ` · 最近使用 ${formatStamp(tok.last_used_at)}` : ""}
                      </span>
                    </div>
                    <div className="node-token-actions">
                      {copyableSecret ? (
                        <button
                          type="button"
                          className="btn ghost xs"
                          onClick={() =>
                            void handleCopy(tok.id, buildJoinCmd(tok.name, copyableSecret))
                          }
                        >
                          {copiedKey === tok.id ? <Check size={12} /> : <Copy size={12} />}
                          <span>{copiedKey === tok.id ? "已复制" : "复制命令"}</span>
                        </button>
                      ) : (
                        <button
                          type="button"
                          className="btn ghost xs"
                          disabled={reissuingId === tok.id || creatingToken}
                          onClick={() => void handleReissueToken(tok)}
                          title="为该机器签发一个新明文令牌以复制完整 Join 命令（不会立即踢掉原令牌）"
                        >
                          {reissuingId === tok.id ? (
                            <Loader2 size={12} className="spin" />
                          ) : (
                            <RefreshCw size={12} />
                          )}
                          <span>生成新命令</span>
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={() => void handleDeleteToken(tok)}
                        title="吊销该接入令牌"
                      >
                        <Trash2 size={12} />
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {/* Nodes Grid */}
        <section className="engines-section">
          <div className="engines-section-head">
            <h3>计算节点列表</h3>
            <span className="engines-section-count">{nodes.length}</span>
          </div>

          <div className="nodes-grid">
            {nodes.map((n) => {
              const online = n.status === "online";
              return (
                <article key={n.id} className={`node-card ${online ? "is-online" : "is-offline"}`}>
                  <div className="node-card-top">
                    <div className={`node-icon-box ${online ? "online" : "offline"}`}>
                      {n.is_local ? <Server size={16} /> : <Laptop size={16} />}
                    </div>
                    <div className="node-card-head">
                      <div className="node-card-name-row">
                        <strong>{n.name}</strong>
                        <span className={`node-status-pill ${online ? "online" : "offline"}`}>
                          {online ? <Wifi size={10} /> : <WifiOff size={10} />}
                          {online ? "在线" : "离线"}
                        </span>
                        {n.is_local && <span className="engine-pill default">主控机</span>}
                      </div>
                      <div className="node-card-sub mono">
                        {n.id} · {n.os || "?"}/{n.arch || "?"}
                        {!n.is_local && online && n.latency_ms ? ` · ${n.latency_ms}ms` : ""}
                      </div>
                    </div>
                  </div>

                  {n.default_workdir && (
                    <div className="node-workdir-row">
                      <Folder size={12} />
                      <span className="mono">{n.default_workdir}</span>
                    </div>
                  )}

                  <div className="node-workers-row">
                    {(n.workers ?? []).length > 0 ? (
                      (n.workers ?? []).map((w) => (
                        <span
                          key={w}
                          className="agent-meta-pill"
                          title={
                            w === "agy-desktop"
                              ? "已识别 Antigravity 桌面端（自动同步历史会话；如需远程调度可安装 agy CLI）"
                              : undefined
                          }
                        >
                          <Cpu size={10} />
                          {w === "agy-desktop" ? "Antigravity 桌面端" : w}
                        </span>
                      ))
                    ) : (
                      <span className="node-muted-hint">未检测到已安装的 Agent CLI</span>
                    )}
                  </div>

                  {!n.is_local && n.sync_status && (
                    <div
                      style={{
                        marginTop: 8,
                        padding: "8px 10px",
                        borderRadius: 8,
                        border: "1px solid var(--border)",
                        background: "var(--bg-subtle, rgba(0,0,0,0.03))",
                        fontSize: 12,
                      }}
                    >
                      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                        <span style={{ display: "inline-flex", alignItems: "center", gap: 6, fontWeight: 500 }}>
                          {n.sync_status.phase === "scanning" || n.sync_status.phase === "uploading" ? (
                            <Loader2 size={12} className="spin" />
                          ) : n.sync_status.phase === "error" ? (
                            <Activity size={12} style={{ color: "var(--amber, #d97706)" }} />
                          ) : (
                            <CheckCircle2 size={12} style={{ color: "var(--emerald, #10b981)" }} />
                          )}
                          <span>
                            {n.sync_status.phase === "scanning"
                              ? "正在扫描本机历史会话..."
                              : n.sync_status.phase === "uploading"
                                ? `正在同步历史会话：${n.sync_status.uploaded}/${n.sync_status.total_delta}（批次 ${n.sync_status.current_batch}/${n.sync_status.total_batches}${n.sync_status.current_adapter ? ` · ${n.sync_status.current_adapter}` : ""}）`
                                : n.sync_status.phase === "error"
                                  ? `同步异常：${n.sync_status.last_error || n.sync_status.message || "稍后重试"}`
                                  : `历史会话已同步：本机共 ${n.sync_status.scanned} 条${n.sync_status.uploaded > 0 ? `（本轮 +${n.sync_status.uploaded}）` : ""}`}
                          </span>
                        </span>
                        <span style={{ color: "var(--muted)", fontSize: 11, whiteSpace: "nowrap" }}>
                          {formatStamp(n.sync_status.updated_at)}
                        </span>
                      </div>
                      {n.sync_status.phase === "uploading" && n.sync_status.total_delta > 0 && (
                        <div
                          style={{
                            marginTop: 6,
                            height: 5,
                            borderRadius: 99,
                            background: "var(--border)",
                            overflow: "hidden",
                          }}
                        >
                          <div
                            style={{
                              height: "100%",
                              width: `${Math.min(100, Math.round(((n.sync_status.uploaded + n.sync_status.failed) * 100) / n.sync_status.total_delta))}%`,
                              background: "var(--accent, #2563eb)",
                              transition: "width 0.3s ease",
                            }}
                          />
                        </div>
                      )}
                    </div>
                  )}

                  <div className="node-card-footer">
                    <span className="node-seen-time">
                      最近心跳 {formatStamp(n.last_seen_at)}
                    </span>
                    <div className="node-card-actions">
                      <button
                        type="button"
                        className="btn ghost xs"
                        disabled={!online || syncingId === n.id}
                        onClick={() => void handleTriggerNodeSync(n, true)}
                        title={
                          n.is_local
                            ? "重新扫描云端本机 CLI 历史并全量自动认领与 AI 打标"
                            : "通过 yamux 隧道指令该机器忽略本地缓存、强制全量重传全部历史会话并自动认领打标"
                        }
                      >
                        {syncingId === n.id ? (
                          <Loader2 size={11} className="spin" />
                        ) : (
                          <RefreshCw size={11} />
                        )}
                        <span>强制重传</span>
                      </button>
                      {!n.is_local && (
                        <>
                          <button
                            type="button"
                            className="btn ghost xs"
                            disabled={!online || pingingId === n.id}
                            onClick={() => void handlePing(n)}
                          >
                            {pingingId === n.id ? (
                              <Loader2 size={11} className="spin" />
                            ) : (
                              <Activity size={11} />
                            )}
                            <span>Ping</span>
                          </button>
                          <button
                            type="button"
                            className="btn ghost xs"
                            disabled={!online}
                            onClick={() => setPtyNode(n)}
                            title="通过 yamux 隧道打开该机器的交互终端"
                          >
                            <TerminalSquare size={11} />
                            <span>远程终端</span>
                          </button>
                          <button
                            type="button"
                            className="btn ghost xs"
                            onClick={() => void handleDeleteNode(n)}
                            title="移除此节点"
                          >
                            <Trash2 size={11} />
                          </button>
                        </>
                      )}
                      <button
                        type="button"
                        className="btn primary xs"
                        disabled={!online}
                        onClick={() => onStartRemoteSession(n, n.default_workdir)}
                      >
                        <MessageSquarePlus size={11} />
                        <span>{n.is_local ? "新建本机会话" : "在此节点开聊"}</span>
                      </button>
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        </section>
      </div>

      {ptyNode && (
        <RemoteTerminalModal node={ptyNode} theme={theme} onClose={() => setPtyNode(null)} />
      )}
    </div>
  );
}
