import { useEffect, useState } from "react";
import { ArrowUpLeft, Check, ChevronRight, FileText, Folder, FolderOpen, GitBranch, Search, X } from "lucide-react";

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

interface Props {
  value: string;
  onChange: (path: string, suggestedName?: string) => void;
  defaultOpen?: boolean;
}

export function DirectoryPicker({ value, onChange, defaultOpen = false }: Props) {
  const [open, setOpen] = useState(defaultOpen);
  const [currentDir, setCurrentDir] = useState("");
  const [parentDir, setParentDir] = useState("");
  const [roots, setRoots] = useState<RootBookmark[]>([]);
  const [entries, setEntries] = useState<DirEntry[]>([]);
  const [filter, setFilter] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  const loadDir = async (targetPath = "", q = "") => {
    setLoading(true);
    setError("");
    try {
      const qs = new URLSearchParams();
      if (targetPath) qs.set("path", targetPath);
      if (q.trim()) qs.set("q", q.trim());
      const res = await fetch(`/api/v1/fs/dirs?${qs.toString()}`);
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setError(err.error || `加载目录失败 (HTTP ${res.status})`);
        return;
      }
      const data = (await res.json()) as DirResponse;
      setCurrentDir(data.current);
      setParentDir(data.parent || "");
      setRoots(data.roots ?? []);
      setEntries(data.entries ?? []);
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (!open) return;
    const timer = setTimeout(() => {
      void loadDir(currentDir || value || "", filter);
    }, filter ? 160 : 0);
    return () => clearTimeout(timer);
  }, [open, currentDir, filter]);

  const selectPath = (p: string, name?: string) => {
    onChange(p, name);
    setOpen(false);
  };

  return (
    <div className="dir-picker">
      <div className="dir-picker-bar">
        <div className={`dir-picker-display ${value ? "has-val" : ""}`} title={value || "未选择目录"}>
          <Folder size={14} className="dir-picker-icon" />
          <span className="dir-picker-path">{value || "选择云端代码目录（可选）"}</span>
          {value && (
            <button
              type="button"
              className="dir-clear-btn"
              title="清除目录"
              onClick={() => onChange("")}
            >
              <X size={12} />
            </button>
          )}
        </div>
        <button
          type="button"
          className={`btn sm ${open ? "primary" : "ghost"}`}
          onClick={() => {
            const next = !open;
            setOpen(next);
            if (next && !currentDir) {
              setFilter("");
            }
          }}
        >
          <FolderOpen size={13} />
          <span>{open ? "收起目录" : "选择目录"}</span>
        </button>
      </div>

      {open && (
        <div className="dir-browser">
          <div className="dir-browser-top">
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
              className="btn ghost xs"
              disabled={!currentDir}
              onClick={() => {
                const seg = currentDir.split("/").filter(Boolean).pop();
                selectPath(currentDir, seg);
              }}
              title={`选中当前浏览目录：${currentDir}`}
            >
              <Check size={12} />
              <span>选当前目录</span>
            </button>
          </div>

          <div className="dir-current-row">
            <span className="dir-current-path" title={currentDir}>{currentDir || "加载中..."}</span>
            <div className="search-input-wrap dir-filter-wrap">
              <Search size={12} className="search-icon" />
              <input
                className="input search-input dir-filter-input"
                placeholder="筛选子目录..."
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
              />
            </div>
          </div>

          {error ? (
            <div className="dir-empty" style={{ color: "var(--red)" }}>{error}</div>
          ) : loading && entries.length === 0 ? (
            <div className="dir-empty">正在读取云端目录...</div>
          ) : entries.length === 0 ? (
            <div className="dir-empty">此目录下暂无匹配的子文件夹</div>
          ) : (
            <div className="dir-list">
              {entries.map((ent) => {
                const selected = value === ent.path;
                return (
                  <div key={ent.path} className={`dir-item ${selected ? "selected" : ""}`}>
                    <button
                      type="button"
                      className="dir-item-select"
                      onClick={() => selectPath(ent.path, ent.name)}
                      title={`点击直接选中：${ent.path}`}
                    >
                      <Folder size={14} className={ent.is_git ? "dir-git-folder" : "dir-plain-folder"} />
                      <span className="dir-item-name">{ent.name}</span>
                      {ent.is_git && (
                        <span className="dir-badge git">
                          <GitBranch size={10} />
                          <span>Git</span>
                        </span>
                      )}
                      {ent.has_docs && (
                        <span className="dir-badge doc" title="含 AGENTS.md / README.md，创建后可一键抓取背景">
                          <FileText size={10} />
                          <span>背景文档</span>
                        </span>
                      )}
                      {selected && <Check size={13} className="engine-option-check" />}
                    </button>
                    <button
                      type="button"
                      className="dir-item-enter"
                      title={`进入子目录：${ent.name}`}
                      onClick={() => {
                        setFilter("");
                        setCurrentDir(ent.path);
                      }}
                    >
                      <ChevronRight size={14} />
                    </button>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
