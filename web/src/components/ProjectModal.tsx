import { useMemo, useState } from "react";
import { FolderPlus, X } from "lucide-react";
import type { Project, WorkerInfo, WorkspaceMount } from "../types";
import { SelectMenu, type SelectOption } from "./SelectMenu";
import { MountListEditor } from "./MountListEditor";

interface Props {
  workers: WorkerInfo[];
  onClose: () => void;
  onCreate: (payload: {
    name: string;
    description: string;
    repo_path: string;
    mounts: WorkspaceMount[];
    worktree_mode: string;
    default_worker: string;
    instructions: string;
  }) => Promise<Project | null>;
}

const WORKER_META: Record<string, { label: string; desc: string }> = {
  claude: { label: "Claude Code", desc: "Anthropic 官方命令行 Agent" },
  codex: { label: "Codex", desc: "OpenAI 官方命令行 Agent" },
  gemini: { label: "Gemini CLI", desc: "Google 官方命令行 Agent" },
  agy: { label: "Antigravity", desc: "Google Antigravity 命令行 Agent" },
  deepseek: { label: "DeepSeek Harness", desc: "dsh 无头会话引擎" },
  pi: { label: "Pi", desc: "轻量多模型编程引擎 · 稳定低成本" },
};

export function ProjectModal({ workers, onClose, onCreate }: Props) {
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [mounts, setMounts] = useState<WorkspaceMount[]>([]);
  const [worktreeMode, setWorktreeMode] = useState("auto");
  const [defaultWorker, setDefaultWorker] = useState("pi");
  const [instructions, setInstructions] = useState("");
  const [submitting, setSubmitting] = useState(false);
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

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!name.trim()) {
      setError("请填写项目名称");
      return;
    }
    setSubmitting(true);
    setError("");
    try {
      const created = await onCreate({
        name: name.trim(),
        description: description.trim(),
        repo_path: mounts[0]?.path || "",
        mounts,
        worktree_mode: worktreeMode === "auto" ? "" : worktreeMode,
        default_worker: defaultWorker,
        instructions: instructions.trim(),
      });
      if (!created) {
        setError("创建失败，请检查服务端状态");
        return;
      }
      onClose();
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal-card modal-wide" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
            <FolderPlus size={17} style={{ color: "var(--accent)" }} />
            <h3>新建项目空间</h3>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭">
            <X size={16} />
          </button>
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="modal-form">
          <div className="field">
            <span>挂载云端目录（支持多个仓库联合开发 · Codex / Claude / Gemini / Agy 自动透传 --add-dir）</span>
            <MountListEditor
              mounts={mounts}
              worktreeMode={worktreeMode}
              onChangeMounts={setMounts}
              onChangeWorktreeMode={setWorktreeMode}
              onFirstMountSuggestedName={(suggested) => {
                if (!name.trim() && suggested) {
                  setName(suggested);
                }
              }}
            />
          </div>

          <div className="field-grid-2">
            <label className="field">
              <span>项目名称 *</span>
              <input
                className="input"
                autoFocus
                placeholder="例如：Axon 控制面 / 后端服务"
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </label>

            <div className="field">
              <span>默认执行引擎</span>
              <SelectMenu
                value={defaultWorker}
                options={workerOptions}
                menuTitle="选择该项目默认引擎"
                align="right"
                onChange={setDefaultWorker}
              />
            </div>
          </div>

          <label className="field">
            <span>一句话简介（可选）</span>
            <input
              className="input"
              placeholder="例如：个人 Super Agent 控制面（Go + TS Web）"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </label>

          <label className="field">
            <span>项目背景与专属指令（Markdown，可选 · 创建后也可在右侧抽屉从仓库一键抓取）</span>
            <textarea
              className="textarea"
              rows={4}
              placeholder="写下项目架构、常用命令、禁止事项或排查口径；该项目下的所有会话和切引擎都会自动携带此背景，并同步写入 OneContext 共享记忆..."
              value={instructions}
              onChange={(e) => setInstructions(e.target.value)}
            />
          </label>

          {error && <div className="feishu-hint" style={{ color: "var(--red)" }}>{error}</div>}

          <div className="modal-actions">
            <button type="button" className="btn ghost" onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn primary" disabled={submitting || !name.trim()}>
              {submitting ? "创建中..." : "创建项目空间"}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
