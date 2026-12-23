import { useEffect, useMemo, useState } from "react";
import { createPortal } from "react-dom";
import {
  ArrowUpLeft,
  Check,
  ChevronRight,
  FileText,
  Folder,
  FolderOpen,
  GitBranch,
  Plus,
  Search,
  Star,
  X,
} from "lucide-react";
import type { WorkspaceMount } from "../types";
import { SelectMenu, type SelectOption } from "./SelectMenu";

interface Props {
  mounts: WorkspaceMount[];
  worktreeMode: string;
  onChangeMounts: (next: WorkspaceMount[]) => void;
  onChangeWorktreeMode: (mode: string) => void;
  onFirstMountSuggestedName?: (name: string) => void;
  compact?: boolean;
}

interface DirEntry {
  name: string;
  path: string;
  is_git: boolean;
  has_docs: boolean;
}

interface RootBookmark {
  label: string;
  path: string;
}

interface DirResponse {
  current: string;
  parent: string;
  roots: RootBookmark[];
  entries: DirEntry[];
}

const ROLE_PRESETS = ["后端", "前端", "引擎", "公共库", "文档"];

const WORKTREE_MODE_OPTIONS: SelectOption[] = [
  {
    value: "auto",
    label: "智能默认（多目录直连 · 单目录隔离）",
    desc: "挂载多个目录时直接工作在原目录，单仓库自动建隔离 Worktree",
  },
  {
    value: "direct",
    label: "直连挂载目录（推荐前后端联调）",
    desc: "直接使用挂载目录，共享本地 node_modules、缓存与 Mutagen 同步",
  },
  {
    value: "worktree",
    label: "会话隔离 Worktree（独立分支）",
    desc: "每次新建对话为每个 Git 仓库创建独立 axon/<session> 工作树",
  },
];

function inferName(path: string): string {
  const clean = path.trim().replace(/\/+$/, "");
  const parts = clean.split("/").filter(Boolean);
  return parts[parts.length - 1] || clean;
}

function displayShortPath(path: string): string {
  return path.replace(/^\/home\/[^/]+/, "~").replace(/^\/Users\/[^/]+/, "~");
}

function normalizeList(list: WorkspaceMount[]): WorkspaceMount[] {
  const out: WorkspaceMount[] = [];
  const seen = new Set<string>();
  for (const item of list) {
    const p = item.path.trim().replace(/\/+$/, "") || (item.path.trim() === "/" ? "/" : "");
    if (!p || seen.has(p)) continue;
    seen.add(p);
    out.push({
      ...item,
      path: p,
      name: (item.name || "").trim() || inferName(p),
      role: (item.role || "").trim(),
    });
  }
  if (out.length > 0 && !out.some((m) => m.primary)) {
    out[0] = { ...out[0], primary: true };
  }
  return out;
}

interface BrowserModalProps {
  existingPaths: Set<string>;
  onClose: () => void;
  onConfirm: (picked: Array<{ path: string; name: string; role: string }>) => void;
}

function DirectoryBrowserModal({ existingPaths, onClose, onConfirm }: BrowserModalProps) {
  const [currentDir, setCurrentDir] = useState("");
  const [parentDir, setParentDir] = useState("");
  const [roots, setRoots] = useState<RootBookmark[]>([]);
  const [entries, setEntries] = useState<DirEntry[]>([]);
  const [filter, setFilter] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<Map<string, { path: string; name: string }>>(() => new Map());
  const [batchRole, setBatchRole] = useState("");

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onClose]);

  useEffect(() => {
    let cancelled = false;
    const timer = window.setTimeout(() => {
      setLoading(true);
      setError("");
      const qs = new URLSearchParams();
      if (currentDir) qs.set("path", currentDir);
      if (filter.trim()) qs.set("q", filter.trim());
      fetch(`/api/v1/fs/dirs?${qs.toString()}`)
        .then(async (res) => {
          if (!res.ok) {
            const err = (await res.json().catch(() => ({}))) as { error?: string };
            throw new Error(err.error || `HTTP ${res.status}`);
          }
          return (await res.json()) as DirResponse;
        })
        .then((data) => {
          if (cancelled) return;
          setCurrentDir(data.current);
          setParentDir(data.parent);
          setRoots(data.roots ?? []);
          setEntries(data.entries ?? []);
        })
        .catch((err) => {
          if (cancelled) return;
          setError(err instanceof Error ? err.message : String(err));
        })
        .finally(() => {
          if (!cancelled) setLoading(false);
        });
    }, 100);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [currentDir, filter]);

  const togglePick = (path: string, name: string) => {
    if (existingPaths.has(path)) return;
    setSelected((prev) => {
      const next = new Map(prev);
      if (next.has(path)) {
        next.delete(path);
      } else {
        next.set(path, { path, name });
      }
      return next;
    });
  };

  const handleConfirm = () => {
    if (selected.size === 0) return;
    const role = batchRole.trim();
    const list = Array.from(selected.values()).map((it) => ({
      path: it.path,
      name: it.name,
      role,
    }));
    onConfirm(list);
  };

  const currentAlreadyMounted = Boolean(currentDir && existingPaths.has(currentDir));
  const currentSelected = Boolean(currentDir && selected.has(currentDir));

  return createPortal(
    <div className="modal-backdrop dir-modal-backdrop" onClick={onClose}>
      <div
        className="modal-card dir-browser-modal"
        role="dialog"
        aria-modal="true"
        aria-label="选择云端挂载目录"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="modal-header">
          <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
            <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
              <FolderOpen size={17} style={{ color: "var(--accent)" }} />
              <h3>选择云端挂载目录</h3>
            </div>
            <span className="dir-modal-sub">支持勾选多个目录一次挂载（例如后端 + 前端仓库联合开发）</span>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭">
            <X size={16} />
          </button>
        </div>

        <div className="dir-modal-toolbar">
          <div className="dir-bookmarks">
            {roots.map((r) => (
              <button
                key={r.path}
                type="button"
                className={`dir-bookmark-btn ${currentDir === r.path ? "active" : ""}`}
                onClick={() => {
                  setFilter("");
                  setCurrentDir(r.path);
                }}
              >
                {r.label}
              </button>
            ))}
            {parentDir && (
              <button
                type="button"
                className="dir-bookmark-btn"
                onClick={() => {
                  setFilter("");
                  setCurrentDir(parentDir);
                }}
                title={`返回上级：${parentDir}`}
              >
                <ArrowUpLeft size={12} />
                <span>上级</span>
              </button>
            )}
          </div>

          <button
            type="button"
            className={`btn xs ${currentSelected ? "primary" : "ghost"}`}
            disabled={!currentDir || currentAlreadyMounted}
            onClick={() => {
              if (currentDir) togglePick(currentDir, inferName(currentDir));
            }}
            title={currentAlreadyMounted ? "当前目录已挂载" : `勾选当前目录：${currentDir}`}
          >
            <Check size={12} />
            <span>{currentAlreadyMounted ? "当前目录已挂载" : currentSelected ? "已选当前目录" : "选当前目录"}</span>
          </button>
        </div>

        <div className="dir-modal-search-bar">
          <span className="dir-modal-cwd" title={currentDir}>
            {currentDir ? displayShortPath(currentDir) : "加载中..."}
          </span>
          <div className="search-input-wrap dir-modal-search-input">
            <Search size={13} className="search-icon" />
            <input
              autoFocus
              className="input search-input sm"
              placeholder="输入关键词快速筛选目录（如 web / services / api）..."
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          </div>
        </div>

        <div className="dir-modal-list">
          {error ? (
            <div className="dir-empty" style={{ color: "var(--red)" }}>
              {error}
            </div>
          ) : loading && entries.length === 0 ? (
            <div className="dir-empty">正在读取云端目录...</div>
          ) : entries.length === 0 ? (
            <div className="dir-empty">此目录下暂无匹配的子文件夹</div>
          ) : (
            entries.map((ent) => {
              const already = existingPaths.has(ent.path);
              const picked = selected.has(ent.path);
              return (
                <div
                  key={ent.path}
                  className={`dir-modal-row ${picked ? "is-picked" : ""} ${already ? "is-existing" : ""}`}
                >
                  <button
                    type="button"
                    className="dir-modal-row-main"
                    disabled={already}
                    onClick={() => togglePick(ent.path, ent.name)}
                    title={ent.path}
                  >
                    <span className={`dir-modal-check ${picked || already ? "checked" : ""}`}>
                      {(picked || already) && <Check size={11} />}
                    </span>
                    <Folder size={15} className={ent.is_git ? "dir-git-folder" : "dir-plain-folder"} />
                    <span className="dir-modal-name">{ent.name}</span>
                    <span className="dir-modal-indicators">
                      {already && <span className="dir-modal-tag existing">已挂载</span>}
                      {ent.is_git && (
                        <span className="dir-modal-icon-tag git" title="Git 仓库">
                          <GitBranch size={12} />
                        </span>
                      )}
                      {ent.has_docs && (
                        <span className="dir-modal-icon-tag doc" title="包含 AGENTS.md / README.md 背景文档">
                          <FileText size={12} />
                        </span>
                      )}
                    </span>
                  </button>
                  <button
                    type="button"
                    className="dir-modal-enter"
                    title={`进入子目录：${ent.name}`}
                    onClick={() => {
                      setFilter("");
                      setCurrentDir(ent.path);
                    }}
                  >
                    <ChevronRight size={15} />
                  </button>
                </div>
              );
            })
          )}
        </div>

        <div className="dir-modal-footer">
          <div className="dir-modal-footer-left">
            <span className="dir-modal-role-label">快捷角色（可选）：</span>
            <div className="mount-role-presets">
              {ROLE_PRESETS.map((preset) => (
                <button
                  key={preset}
                  type="button"
                  className={`mount-preset-chip ${batchRole === preset ? "active" : ""}`}
                  onClick={() => setBatchRole((cur) => (cur === preset ? "" : preset))}
                >
                  {preset}
                </button>
              ))}
            </div>
          </div>
          <div className="dir-modal-footer-right">
            <button type="button" className="btn ghost sm" onClick={onClose}>
              取消
            </button>
            <button
              type="button"
              className="btn primary sm"
              disabled={selected.size === 0}
              onClick={handleConfirm}
            >
              <Plus size={13} />
              <span>{selected.size > 0 ? `挂载已选 (${selected.size})` : "请先勾选目录"}</span>
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body
  );
}

export function MountListEditor({
  mounts,
  worktreeMode,
  onChangeMounts,
  onChangeWorktreeMode,
  onFirstMountSuggestedName,
  compact,
}: Props) {
  const [browserOpen, setBrowserOpen] = useState(false);

  const existingPaths = useMemo(() => new Set(mounts.map((m) => m.path)), [mounts]);

  const handleConfirmPicked = (picked: Array<{ path: string; name: string; role: string }>) => {
    if (picked.length === 0) return;
    const wasEmpty = mounts.length === 0;
    const additions: WorkspaceMount[] = picked.map((it, idx) => ({
      name: it.name || inferName(it.path),
      role: it.role,
      path: it.path,
      primary: wasEmpty && idx === 0,
    }));
    const next = normalizeList([...mounts, ...additions]);
    onChangeMounts(next);
    if (wasEmpty && onFirstMountSuggestedName && next[0]) {
      onFirstMountSuggestedName(next[0].name || inferName(next[0].path));
    }
    setBrowserOpen(false);
  };

  const handleSetPrimary = (idx: number) => {
    if (idx <= 0 || idx >= mounts.length) return;
    const chosen = { ...mounts[idx], primary: true };
    const rest = mounts.filter((_, i) => i !== idx).map((m) => ({ ...m, primary: false }));
    onChangeMounts([chosen, ...rest]);
  };

  const handleUpdateRole = (idx: number, role: string) => {
    const next = mounts.map((m, i) => (i === idx ? { ...m, role } : m));
    onChangeMounts(next);
  };

  const handleRemove = (idx: number) => {
    const next = normalizeList(mounts.filter((_, i) => i !== idx));
    onChangeMounts(next);
  };

  return (
    <div className={`mount-editor ${compact ? "is-compact" : ""}`}>
      {mounts.length > 0 && (
        <div className="mount-list">
          {mounts.map((m, idx) => (
            <div key={m.path} className={`mount-row ${m.primary ? "is-primary" : ""}`}>
              <div className="mount-row-head">
                <Folder size={13} className="mount-row-icon" />
                <strong className="mount-row-name" title={m.name || inferName(m.path)}>
                  {m.name || inferName(m.path)}
                </strong>
                <button
                  type="button"
                  className="icon-btn xs mount-remove-btn"
                  onClick={() => handleRemove(idx)}
                  title="移除该挂载目录"
                  aria-label="移除目录"
                >
                  <X size={13} />
                </button>
              </div>

              <div className="mount-row-path" title={m.path}>
                {displayShortPath(m.path)}
              </div>

              <div className="mount-row-meta">
                {m.primary ? (
                  <span className="mount-primary-pill" title="Agent 默认工作目录 (cwd)">
                    主目录
                  </span>
                ) : (
                  <button
                    type="button"
                    className="mount-action-link"
                    onClick={() => handleSetPrimary(idx)}
                    title="设为 Agent 默认启动目录 (cwd)"
                  >
                    <Star size={11} />
                    <span>设为主目录</span>
                  </button>
                )}
                <input
                  type="text"
                  className="mount-role-input"
                  placeholder="角色标签（后端/前端）"
                  value={m.role || ""}
                  onChange={(e) => handleUpdateRole(idx, e.target.value)}
                  aria-label="目录角色标签"
                />
              </div>
            </div>
          ))}
        </div>
      )}

      <button
        type="button"
        className="mount-add-trigger"
        onClick={() => setBrowserOpen(true)}
      >
        <Plus size={13} />
        <span>{mounts.length === 0 ? "选择并挂载云端目录（支持多选）" : "添加更多挂载目录（前后端 / 多仓联调）"}</span>
      </button>

      {mounts.length > 0 && (
        <div className="mount-mode-row">
          <span className="mount-mode-label">工作目录策略</span>
          <SelectMenu
            value={worktreeMode || "auto"}
            options={WORKTREE_MODE_OPTIONS}
            menuTitle="选择新建对话时的 Git 工作目录策略"
            align="right"
            onChange={onChangeWorktreeMode}
          />
        </div>
      )}

      {browserOpen && (
        <DirectoryBrowserModal
          existingPaths={existingPaths}
          onClose={() => setBrowserOpen(false)}
          onConfirm={handleConfirmPicked}
        />
      )}
    </div>
  );
}
