import { useRef, useState } from "react";
import { useLocation } from "wouter";
import { ArrowRight, Folder, FolderUp, Laptop, Server, Upload, X } from "lucide-react";
import { useUIStore } from "../stores/uiStore";
import type { Project } from "../types";
import { SelectMenu } from "./SelectMenu";

interface Props {
  projects: Project[];
  onClose: () => void;
  onCompleted: (summary: { uploaded: number; indexed: number; adopted: number }) => void;
}

function isSessionFile(name: string): boolean {
  const lower = name.toLowerCase();
  return lower.endsWith(".jsonl") || lower.endsWith(".jsonl.zst") || lower.endsWith(".jsonl.zstd");
}

function sanitizeSegment(raw: string): string {
  return raw
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9-_]/g, "");
}

function canonicalUploadFileName(relPath: string): string {
  const norm = relPath.replace(/\\/g, "/").replace(/^\/+|\/+$/g, "");
  const parts = norm.split("/").filter(Boolean);
  const base = parts[parts.length - 1] || relPath;
  if (
    base === "transcript_full.jsonl" ||
    base === "transcript.jsonl" ||
    base.startsWith("session.")
  ) {
    for (let i = parts.length - 2; i >= 0; i--) {
      const seg = parts[i];
      if (seg && seg !== "logs" && seg !== ".system_generated") {
        const prefix = sanitizeSegment(seg);
        if (prefix) return `${prefix}__${base}`;
      }
    }
  }
  return base;
}

export function LocalImportModal({ projects, onClose, onCompleted }: Props) {
  const [, setLocation] = useLocation();
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);
  const [sourceHost, setSourceHost] = useState("mac");
  const [adapter, setAdapter] = useState("auto");
  const [autoAdopt, setAutoAdopt] = useState(true);
  const [targetProjectID, setTargetProjectID] = useState("");
  const [pickedFiles, setPickedFiles] = useState<File[]>([]);
  const [uploading, setUploading] = useState(false);
  const [progress, setProgress] = useState("");
  const [error, setError] = useState("");
  const [doneMsg, setDoneMsg] = useState("");

  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const dirInputRef = useRef<HTMLInputElement | null>(null);

  const handleGoToNodes = () => {
    setSettingsSection("infra");
    onClose();
    setLocation("/settings");
  };

  const addFileList = (list: FileList | null) => {
    if (!list || list.length === 0) return;
    const valid = Array.from(list).filter((f) => isSessionFile(f.name));
    if (valid.length === 0) {
      setError("未找到 .jsonl / .jsonl.zst / .jsonl.zstd 格式的会话日志文件");
      return;
    }
    setError("");
    setDoneMsg("");
    setPickedFiles(valid);
  };

  const handleUpload = async () => {
    if (pickedFiles.length === 0 || uploading) return;
    setUploading(true);
    setError("");
    setDoneMsg("");

    const chunkSize = 35;
    let totalUploaded = 0;
    let totalIndexed = 0;
    let totalAdopted = 0;
    let totalFailed = 0;

    try {
      for (let i = 0; i < pickedFiles.length; i += chunkSize) {
        const chunk = pickedFiles.slice(i, i + chunkSize);
        setProgress(`正在上传并解析第 ${Math.min(i + chunk.length, pickedFiles.length)} / ${pickedFiles.length} 个会话文件...`);

        const form = new FormData();
        form.append("source_host", sourceHost.trim() || "mac");
        form.append("adapter", adapter);
        form.append("auto_adopt", autoAdopt ? "true" : "false");
        if (autoAdopt && targetProjectID) {
          form.append("project_id", targetProjectID);
        }
        const fileMtimes: Record<string, number> = {};
        const uploadEntries = chunk.map((f) => {
          const relName = (f as File & { webkitRelativePath?: string }).webkitRelativePath || f.name;
          const uploadName = canonicalUploadFileName(relName);
          if (typeof f.lastModified === "number" && f.lastModified > 0) {
            fileMtimes[uploadName] = Math.floor(f.lastModified / 1000);
          }
          return { file: f, uploadName };
        });
        if (Object.keys(fileMtimes).length > 0) {
          form.append("file_mtimes", JSON.stringify(fileMtimes));
        }
        for (const { file, uploadName } of uploadEntries) {
          form.append("files", file, uploadName);
        }

        const res = await fetch("/api/v1/external-sessions/upload", {
          method: "POST",
          body: form,
        });
        if (!res.ok) {
          const err = (await res.json().catch(() => ({}))) as { error?: string };
          setError(err.error || `上传失败 (HTTP ${res.status})`);
          return;
        }
        const data = (await res.json()) as {
          uploaded?: number;
          indexed?: number;
          adopted?: unknown[];
          failed?: string[];
        };
        totalUploaded += data.uploaded ?? 0;
        totalIndexed += data.indexed ?? 0;
        totalAdopted += data.adopted?.length ?? 0;
        totalFailed += data.failed?.length ?? 0;
      }

      setDoneMsg(
        `迁移完成：上传 ${totalUploaded} 个文件，建立 ${totalIndexed} 条索引` +
          (totalAdopted > 0 ? `，已直接认领 ${totalAdopted} 条会话` : "") +
          (totalFailed > 0 ? `（${totalFailed} 条跳过/失败）` : "")
      );
      setPickedFiles([]);
      onCompleted({ uploaded: totalUploaded, indexed: totalIndexed, adopted: totalAdopted });
    } catch (err) {
      setError(`上传异常：${String(err)}`);
    } finally {
      setUploading(false);
      setProgress("");
    }
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal-card modal-wide local-import-modal" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
            <Laptop size={17} style={{ color: "var(--accent)" }} />
            <h3>从本机一键迁移全部 Agent 会话上云</h3>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭">
            <X size={16} />
          </button>
        </div>

        <div className="local-import-sections">
          {/* 方式一：通过计算节点自动增量同步 */}
          <section className="local-import-box">
            <div className="local-import-box-head">
              <span className="local-import-step">方式一 · 推荐（接入计算节点自动同步）</span>
              <span className="local-import-sub">支持 HTTPS · Token 鉴权 · 每 60 秒后台增量同步</span>
            </div>
            <p className="local-import-desc">
              在 Mac 或其他开发机运行 <code>axon node join</code> 接入后，会自动持续增量同步本机{" "}
              <strong>Claude / Codex / Gemini / Antigravity / Pi / DeepSeek</strong> 全部历史会话上云，并支持远程跑 Agent 与开终端。
            </p>
            <div>
              <button type="button" className="btn ghost sm" onClick={handleGoToNodes}>
                <Server size={13} />
                <span>前往「设置 → 引擎与节点」生成接入命令</span>
                <ArrowRight size={13} />
              </button>
            </div>
          </section>

          {/* 方式二：网页直接选择目录 / 文件上传 */}
          <section className="local-import-box">
            <div className="local-import-box-head">
              <span className="local-import-step">方式二 · 网页直接上传本机文件夹或日志</span>
              <span className="local-import-sub">支持拖拽或选择 ~/.claude / ~/.codex / ~/.gemini / ~/.pi / ~/.dsh 目录</span>
            </div>

            <div
              className="local-dropzone"
              onDragOver={(e) => {
                e.preventDefault();
                e.dataTransfer.dropEffect = "copy";
              }}
              onDrop={(e) => {
                e.preventDefault();
                addFileList(e.dataTransfer.files);
              }}
            >
              <Upload size={18} style={{ color: "var(--accent)" }} />
              <div className="local-dropzone-text">
                {pickedFiles.length > 0 ? (
                  <strong>已选中 {pickedFiles.length} 个会话日志文件，点击下方按钮立即上云</strong>
                ) : (
                  <span>拖拽 `.jsonl` / `.jsonl.zst` 会话文件到此处，或选择本机文件夹</span>
                )}
              </div>
              <div className="local-dropzone-actions">
                <button type="button" className="btn ghost sm" onClick={() => dirInputRef.current?.click()}>
                  <FolderUp size={13} />
                  <span>选择本机目录</span>
                </button>
                <button type="button" className="btn ghost sm" onClick={() => fileInputRef.current?.click()}>
                  <Upload size={13} />
                  <span>选择会话文件</span>
                </button>
              </div>
              <input
                ref={fileInputRef}
                type="file"
                multiple
                accept=".jsonl,.zst,.zstd"
                style={{ display: "none" }}
                onChange={(e) => addFileList(e.target.files)}
              />
              <input
                ref={dirInputRef}
                type="file"
                multiple
                {...({ webkitdirectory: "", directory: "" } as Record<string, string>)}
                style={{ display: "none" }}
                onChange={(e) => addFileList(e.target.files)}
              />
            </div>

            <div className="field-grid-2">
              <label className="field">
                <span>来源设备标识</span>
                <input
                  className="input sm"
                  value={sourceHost}
                  onChange={(e) => setSourceHost(e.target.value)}
                  placeholder="mac"
                />
              </label>

              <div className="field">
                <span>Agent 类型</span>
                <SelectMenu
                  value={adapter}
                  align="right"
                  options={[
                    { value: "auto", label: "自动识别（推荐）", desc: "根据文件名与内容自动区分" },
                    { value: "claude", label: "Claude Code", dotClass: "w-claude" },
                    { value: "codex", label: "Codex", dotClass: "w-codex" },
                    { value: "gemini", label: "Gemini CLI", dotClass: "w-gemini" },
                    { value: "agy", label: "Antigravity (Agy)", dotClass: "w-agy" },
                    { value: "deepseek", label: "DeepSeek Harness", dotClass: "w-deepseek" },
                    { value: "pi", label: "Pi", dotClass: "w-pi" },
                  ]}
                  onChange={setAdapter}
                />
              </div>
            </div>

            <div className="local-adopt-row">
              <label className="switch-row">
                <input
                  type="checkbox"
                  checked={autoAdopt}
                  onChange={(e) => setAutoAdopt(e.target.checked)}
                />
                <span>上传后自动认领进会话并后台 AI 打标分类（推荐；取消勾选则仅存盘审计）</span>
              </label>
              {autoAdopt && projects.length > 0 && (
                <SelectMenu
                  value={targetProjectID}
                  variant="compact"
                  align="right"
                  direction="up"
                  placeholder="自动匹配 / 临时会话"
                  leadingIcon={<Folder size={13} />}
                  options={[
                    { value: "", label: "自动匹配 / 临时会话" },
                    ...projects.map((p) => ({
                      value: p.id,
                      label: p.name,
                      icon: <Folder size={13} className="project-folder-icon" />,
                    })),
                  ]}
                  onChange={setTargetProjectID}
                />
              )}
            </div>

            {progress && <div className="feishu-hint">{progress}</div>}
            {doneMsg && <div className="feishu-toast">{doneMsg}</div>}
            {error && <div className="feishu-hint" style={{ color: "var(--red)" }}>{error}</div>}
          </section>
        </div>

        <div className="modal-actions">
          <button type="button" className="btn ghost" onClick={onClose}>
            关闭
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={pickedFiles.length === 0 || uploading}
            onClick={() => void handleUpload()}
          >
            <Upload size={13} />
            <span>{uploading ? "上传解析中..." : `上传并迁移 (${pickedFiles.length})`}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
