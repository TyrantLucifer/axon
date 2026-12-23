import { useState } from "react";
import { Check, Copy, Download, Film, Image as ImageIcon, Maximize2, Music, X } from "lucide-react";
import { copyText } from "../utils/clipboard";
import { withBasePath } from "../utils/basePath";

export interface MediaBlockProps {
  sessionId: string;
  kind: "image" | "video" | "audio";
  path: string;
  title?: string;
  prompt?: string;
  worker?: string;
}

const IMAGE_EXTS = new Set([".png", ".jpg", ".jpeg", ".webp", ".gif", ".svg", ".avif", ".bmp"]);
const VIDEO_EXTS = new Set([".mp4", ".webm", ".mov", ".m4v", ".ogv"]);
const AUDIO_EXTS = new Set([".mp3", ".wav", ".ogg", ".m4a", ".flac"]);

export function detectMediaKindFromPath(rawPath: string): "image" | "video" | "audio" | null {
  const clean = rawPath.split(/[?#]/)[0].trim().toLowerCase();
  const dot = clean.lastIndexOf(".");
  if (dot < 0) return null;
  const ext = clean.slice(dot);
  if (IMAGE_EXTS.has(ext)) return "image";
  if (VIDEO_EXTS.has(ext)) return "video";
  if (AUDIO_EXTS.has(ext)) return "audio";
  return null;
}

export function buildSessionMediaUrl(sessionId: string, rawPath: string, download = false): string {
  const s = rawPath.trim();
  if (/^(https?:|data:|blob:)/i.test(s)) {
    return s;
  }
  const base = withBasePath(
    `/api/v1/sessions/${encodeURIComponent(sessionId)}/media?path=${encodeURIComponent(s)}`
  );
  return download ? `${base}&download=1` : base;
}

function baseName(p: string): string {
  const clean = p.replace(/^file:\/\//i, "").split(/[?#]/)[0];
  const parts = clean.split("/");
  return parts[parts.length - 1] || clean;
}

export function MediaBlock({ sessionId, kind, path, title, prompt, worker }: MediaBlockProps) {
  const [lightbox, setLightbox] = useState(false);
  const [copied, setCopied] = useState(false);
  const [loadErr, setLoadErr] = useState(false);

  const src = buildSessionMediaUrl(sessionId, path, false);
  // Reuse the exact same URL as <img>/<video>/<audio> on same-origin so clicking
  // "下载" hits the browser cache immediately instead of re-downloading the file.
  const downloadHref = src.startsWith("/") ? src : buildSessionMediaUrl(sessionId, path, true);
  const fileLabel = baseName(path);

  const handleCopyPath = () => {
    void copyText(path);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1600);
  };

  return (
    <>
      <div className="media-card">
        <div className="media-card-head">
          <div className="media-card-title">
            {kind === "video" ? (
              <Film size={13} />
            ) : kind === "audio" ? (
              <Music size={13} />
            ) : (
              <ImageIcon size={13} />
            )}
            <span>{title || (kind === "video" ? "AI 生成视频" : kind === "audio" ? "AI 生成音频" : "AI 生成图片")}</span>
            {worker && <span className={`worker-chip w-${worker}`}>{worker}</span>}
          </div>
          <div className="media-card-actions">
            {kind === "image" && !loadErr && (
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => setLightbox(true)}
                title="放大查看原图"
              >
                <Maximize2 size={12} />
                <span>原图</span>
              </button>
            )}
            <a
              className="btn ghost xs"
              href={downloadHref}
              download={fileLabel}
              title={`下载 ${fileLabel}`}
            >
              <Download size={12} />
              <span>下载</span>
            </a>
            <button
              type="button"
              className="btn ghost xs"
              onClick={handleCopyPath}
              title={path}
            >
              {copied ? <Check size={12} /> : <Copy size={12} />}
              <span>{copied ? "已复制" : "路径"}</span>
            </button>
          </div>
        </div>

        <div className="media-card-stage">
          {loadErr ? (
            <div className="media-card-error">
              <span>媒体加载失败或文件已被清理：</span>
              <code>{path}</code>
            </div>
          ) : kind === "video" ? (
            <video
              className="media-video"
              src={src}
              controls
              playsInline
              preload="metadata"
              onError={() => setLoadErr(true)}
            />
          ) : kind === "audio" ? (
            <audio
              className="media-audio"
              src={src}
              controls
              preload="metadata"
              onError={() => setLoadErr(true)}
            />
          ) : (
            <button
              type="button"
              className="media-img-btn"
              onClick={() => setLightbox(true)}
              title="点击查看大图"
            >
              <img
                className="media-img"
                src={src}
                alt={prompt || title || fileLabel}
                loading="lazy"
                onError={() => setLoadErr(true)}
              />
            </button>
          )}
        </div>

        {(prompt || fileLabel) && (
          <div className="media-card-foot">
            {prompt && <p className="media-prompt">{prompt}</p>}
            <span className="media-path-chip" title={path}>
              {fileLabel}
            </span>
          </div>
        )}
      </div>

      {lightbox && kind === "image" && (
        <div
          className="media-lightbox"
          role="dialog"
          aria-label="图片预览"
          onClick={() => setLightbox(false)}
        >
          <div className="media-lightbox-bar" onClick={(e) => e.stopPropagation()}>
            <span className="media-lightbox-name">{fileLabel}</span>
            <div style={{ display: "flex", gap: 8 }}>
              <a className="btn ghost sm" href={downloadHref} download={fileLabel}>
                <Download size={13} />
                <span>下载原图</span>
              </a>
              <button
                type="button"
                className="icon-btn"
                onClick={() => setLightbox(false)}
                title="关闭 (Esc)"
              >
                <X size={16} />
              </button>
            </div>
          </div>
          <img
            className="media-lightbox-img"
            src={src}
            alt={prompt || fileLabel}
            onClick={(e) => e.stopPropagation()}
          />
          {prompt && (
            <div className="media-lightbox-caption" onClick={(e) => e.stopPropagation()}>
              {prompt}
            </div>
          )}
        </div>
      )}
    </>
  );
}
