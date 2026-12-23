import { useEffect, useMemo, useState } from "react";
import { Download, FolderKanban, Save, Trash2, X } from "lucide-react";
import type { Project, ProjectContextDraft, WorkerInfo, WorkspaceMount } from "../types";
import { SelectMenu, type SelectOption } from "./SelectMenu";
import { MountListEditor } from "./MountListEditor";

interface Props {
  project: Project;
  workers: WorkerInfo[];
  onClose: () => void;
  onSaved: (updated: Project) => void;
  onDeleted: (projectID: string) => void;
}

const WORKER_META: Record<string, { label: string; desc: string }> = {
  claude: { label: "Claude Code", desc: "Anthropic 官方命令行 Agent" },
  codex: { label: "Codex", desc: "OpenAI 官方命令行 Agent" },
  gemini: { label: "Gemini CLI", desc: "Google 官方命令行 Agent" },
  agy: { label: "Antigravity", desc: "Google Antigravity 命令行 Agent" },
  deepseek: { label: "DeepSeek Harness", desc: "dsh 无头会话引擎" },
  pi: { label: "Pi", desc: "轻量多模型编程引擎 · 稳定低成本" },
};

function projectInitialMounts(project: Project): WorkspaceMount[] {
  if (project.mounts && project.mounts.length > 0) {
    return project.mounts;
  }
  if (project.repo_path) {
    const clean = project.repo_path.replace(/\/+$/, "");
    const name = clean.split("/").filter(Boolean).pop() || clean;
    return [{ name, path: clean, primary: true }];
  }
  return [];
}

export function ProjectDrawer({ project, workers, onClose, onSaved, onDeleted }: Props) {
  const [name, setName] = useState(project.name);
  const [description, setDescription] = useState(project.description || "");
  const [mounts, setMounts] = useState<WorkspaceMount[]>(() => projectInitialMounts(project));
  const [worktreeMode, setWorktreeMode] = useState(project.worktree_mode || "auto");
  const [defaultWorker, setDefaultWorker] = useState(project.default_worker || "pi");
  const [instructions, setInstructions] = useState(project.instructions || "");

  const [saving, setSaving] = useState(false);
  const [importing, setImporting] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [toast, setToast] = useState("");
  const [error, setError] = useState("");

  const workerOptions: SelectOption[] = useMemo(
    () =>
      workers.map((w) => ({
        value: w.name,
        label: WORKER_META[w.name]?.label || w.name,
        desc: WORKER_META[w.name]?.desc,
        dotClass: `w-${w.name}`,
      })),
    [workers]
  );

  useEffect(() => {
    setName(project.name);
    setDescription(project.description || "");
    setMounts(projectInitialMounts(project));
    setWorktreeMode(project.worktree_mode || "auto");
    setDefaultWorker(project.default_worker || "pi");
    setInstructions(project.instructions || "");
    setConfirmDelete(false);
    setToast("");
    setError("");
  }, [project.id]);

  const handleSave = async () => {
    if (!name.trim()) {
      setError("项目名称不能为空");
      return;
    }
    setSaving(true);
    setError("");
    setToast("");
    try {
      const res = await fetch(`/api/v1/projects/${project.id}`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: name.trim(),
          description: description.trim(),
          repo_path: mounts[0]?.path || "",
          mounts,
          worktree_mode: worktreeMode === "auto" ? "" : worktreeMode,
          default_worker: defaultWorker,
          instructions,
        }),
      });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setError(err.error || `保存失败 (HTTP ${res.status})`);
        return;
      }
      const updated = (await res.json()) as Project;
      onSaved(updated);
      setToast("项目配置与背景知识已保存，并已同步至 OneContext 共享记忆。");
    } finally {
      setSaving(false);
    }
  };

  const handleImportFromRepo = async () => {
    setImporting(true);
    setError("");
    setToast("");
    try {
      const pre = await fetch(`/api/v1/projects/${project.id}`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: name.trim() || project.name,
          description: description.trim(),
          repo_path: mounts[0]?.path || "",
          mounts,
          worktree_mode: worktreeMode === "auto" ? "" : worktreeMode,
          default_worker: defaultWorker,
          instructions,
        }),
      });
      if (pre.ok) {
        onSaved((await pre.json()) as Project);
      }
      const res = await fetch(`/api/v1/projects/${project.id}/import-context`, { method: "POST" });
      if (!res.ok) {
        const err = (await res.json().catch(() => ({}))) as { error?: string };
        setError(err.error || "未能从仓库读取背景文档");
        return;
      }
      const draft = (await res.json()) as ProjectContextDraft;
      setInstructions((prev) => (prev.trim() ? `${prev.trim()}\n\n---\n\n${draft.content}` : draft.content));
      setToast(`已抓取 ${draft.sources.join("、")} 作为背景草稿，确认后点击「保存」生效。`);
    } finally {
      setImporting(false);
    }
  };

  const handleDelete = async () => {
    setDeleting(true);
    setError("");
    try {
      const res = await fetch(`/api/v1/projects/${project.id}`, { method: "DELETE" });
      if (!res.ok) {
        setError("删除项目失败");
        return;
      }
      onDeleted(project.id);
      onClose();
    } finally {
      setDeleting(false);
    }
  };

  return (
    <aside className="project-drawer" aria-label="项目空间背景抽屉">
      <div className="project-drawer-head">
        <div className="project-drawer-title">
          <FolderKanban size={16} style={{ color: "var(--accent)" }} />
          <span>项目背景与配置</span>
        </div>
        <button type="button" className="icon-btn" onClick={onClose} title="收起抽屉">
          <X size={15} />
        </button>
      </div>

      <div className="project-drawer-body">
        <label className="field">
          <span>项目名称</span>
          <input className="input sm" value={name} onChange={(e) => setName(e.target.value)} />
        </label>

        <label className="field">
          <span>简介</span>
          <input
            className="input sm"
            placeholder="一句话说明项目用途..."
            value={description}
            onChange={(e) => setDescription(e.target.value)}
          />
        </label>

        <div className="field">
          <span>云端挂载目录（{mounts.length} 个 · 支持多仓协同开发）</span>
          <MountListEditor
            mounts={mounts}
            worktreeMode={worktreeMode}
            onChangeMounts={setMounts}
            onChangeWorktreeMode={setWorktreeMode}
            compact
          />
        </div>

        <div className="field">
          <span>默认引擎</span>
          <SelectMenu
            value={defaultWorker}
            options={workerOptions}
            menuTitle="选择该项目默认引擎"
            align="right"
            onChange={setDefaultWorker}
          />
        </div>

        <div className="field">
          <div className="drawer-label-row">
            <span>项目背景与专属指令（Markdown）</span>
            <button
              type="button"
              className="btn ghost xs"
              disabled={importing || mounts.length === 0}
              onClick={() => void handleImportFromRepo()}
              title="从全部挂载目录读取 AGENTS.md / CLAUDE.md / README.md 合并为背景草稿（不会修改仓库）"
            >
              <Download size={12} />
              <span>{importing ? "抓取中..." : "从仓库抓取"}</span>
            </button>
          </div>
          <textarea
            className="textarea drawer-textarea"
            rows={10}
            placeholder="在此编写该项目的技术栈、代码规范、排障口径、常用命令或上下文背景。本项目下新建对话及中途切引擎时都会自动注入，同时写入 OneContext 记忆库..."
            value={instructions}
            onChange={(e) => setInstructions(e.target.value)}
          />
        </div>
      </div>

      {(toast || error) && (
        <div className="project-drawer-notice">
          {toast && <div className="feishu-toast">{toast}</div>}
          {error && <div className="feishu-hint" style={{ color: "var(--red)" }}>{error}</div>}
        </div>
      )}

      <div className="project-drawer-footer">
        {confirmDelete ? (
          <div className="drawer-delete-confirm">
            <span>删除后会话将安全移回「临时会话」，确认？</span>
            <div style={{ display: "flex", gap: 6 }}>
              <button type="button" className="btn danger xs" disabled={deleting} onClick={() => void handleDelete()}>
                {deleting ? "删除中" : "确认删除"}
              </button>
              <button type="button" className="btn ghost xs" onClick={() => setConfirmDelete(false)}>
                取消
              </button>
            </div>
          </div>
        ) : (
          <>
            <button
              type="button"
              className="btn ghost sm"
              style={{ color: "var(--red)" }}
              onClick={() => setConfirmDelete(true)}
            >
              <Trash2 size={13} />
              <span>删除项目</span>
            </button>
            <button type="button" className="btn primary sm" disabled={saving} onClick={() => void handleSave()}>
              <Save size={13} />
              <span>{saving ? "保存中..." : "保存背景"}</span>
            </button>
          </>
        )}
      </div>
    </aside>
  );
}
