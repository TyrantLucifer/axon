import { useEffect, useId, useRef, useState } from "react";
import { copyText } from "../utils/clipboard";
import { isChunkLoadError } from "../utils/chunkRecovery";
import { Check, Code2, Copy, Download, Eye, Maximize2, RefreshCw, X, ZoomIn, ZoomOut } from "lucide-react";

let mermaidPromise: Promise<typeof import("mermaid")> | null = null;
let renderQueue: Promise<void> = Promise.resolve();
const mermaidSvgCache = new Map<string, string>();

function loadMermaid() {
  if (!mermaidPromise) {
    mermaidPromise = import("mermaid").catch((err) => {
      mermaidPromise = null;
      throw err;
    });
  }
  return mermaidPromise;
}

function getDocumentTheme(): { id: string; mode: "light" | "dark" } {
  const id = document.documentElement.getAttribute("data-theme") || "agy-light";
  const modeAttr = document.documentElement.getAttribute("data-theme-mode");
  const mode = modeAttr === "dark" || id.endsWith("-dark") || id === "dark" ? "dark" : "light";
  return { id, mode };
}

function enqueueRender(fn: () => Promise<void>): Promise<void> {
  const next = renderQueue.then(fn, fn);
  renderQueue = next.catch(() => {});
  return next;
}

export function MermaidBlock({ code }: { code: string }) {
  const reactId = useId().replace(/[^a-zA-Z0-9]/g, "");
  const seqRef = useRef(0);

  const [theme, setTheme] = useState<{ id: string; mode: "light" | "dark" }>(() => getDocumentTheme());
  const cacheKey = `${theme.id}:${code.trim()}`;
  const [svg, setSvg] = useState<string>(() => mermaidSvgCache.get(cacheKey) || "");
  const [renderErr, setRenderErr] = useState<string>("");
  const [chunkStale, setChunkStale] = useState(false);
  const [showSource, setShowSource] = useState(false);
  const [copied, setCopied] = useState(false);
  const [lightbox, setLightbox] = useState(false);
  const [zoom, setZoom] = useState(1);

  // Watch document theme changes so diagrams re-render cleanly across all 5 themes.
  useEffect(() => {
    const observer = new MutationObserver(() => {
      setTheme(getDocumentTheme());
    });
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["data-theme", "data-theme-mode"],
    });
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (!lightbox) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setLightbox(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [lightbox]);

  useEffect(() => {
    const trimmed = code.trim();
    if (!trimmed) return;
    const key = `${theme.id}:${trimmed}`;
    const cached = mermaidSvgCache.get(key);
    if (cached) {
      setSvg(cached);
      setRenderErr("");
      setChunkStale(false);
      return;
    }

    let cancelled = false;
    const timer = window.setTimeout(() => {
      void enqueueRender(async () => {
        if (cancelled) return;
        const renderId = `axon_mmd_${reactId}_${++seqRef.current}`;
        try {
          const mod = await loadMermaid();
          const mermaid = mod.default;
          const isDark = theme.mode === "dark";
          const isAgyLight = theme.id === "agy-light";
          mermaid.initialize({
            startOnLoad: false,
            securityLevel: "strict",
            suppressErrorRendering: true,
            fontFamily:
              '"PingFang SC", "Hiragino Sans GB", "Noto Sans SC", -apple-system, BlinkMacSystemFont, sans-serif',
            theme: isDark ? "dark" : "base",
            themeVariables: isDark
              ? {
                  darkMode: true,
                  background: theme.id === "agy-dark" ? "#13151a" : "#181c25",
                  primaryColor: theme.id === "agy-dark" ? "#1f222a" : "#1f2a44",
                  primaryBorderColor: theme.id === "agy-dark" ? "#525866" : "#639bff",
                  primaryTextColor: "#eceef2",
                  secondaryColor: "#1b1e26",
                  tertiaryColor: "#161920",
                  lineColor: "#8b93a5",
                  fontSize: "13px",
                }
              : isAgyLight
              ? {
                  darkMode: false,
                  background: "#ffffff",
                  primaryColor: "#f7f7f9",
                  primaryBorderColor: "#d4d4dc",
                  primaryTextColor: "#18181b",
                  secondaryColor: "#fafafa",
                  secondaryBorderColor: "#e4e4e9",
                  tertiaryColor: "#f4f4f6",
                  lineColor: "#71717a",
                  edgeLabelBackground: "#ffffff",
                  fontSize: "13px",
                }
              : {
                  darkMode: false,
                  background: "#ffffff",
                  primaryColor: "#eef4ff",
                  primaryBorderColor: "#3b5bdb",
                  primaryTextColor: "#191b22",
                  secondaryColor: "#f6f5f1",
                  secondaryBorderColor: "#d4d1c7",
                  tertiaryColor: "#faf9f5",
                  lineColor: "#64748b",
                  edgeLabelBackground: "#ffffff",
                  fontSize: "13px",
                },
          });

          const res = await mermaid.render(renderId, trimmed);
          mermaidSvgCache.set(key, res.svg);
          if (mermaidSvgCache.size > 120) {
            const firstKey = mermaidSvgCache.keys().next().value;
            if (firstKey) mermaidSvgCache.delete(firstKey);
          }
          if (!cancelled) {
            setSvg(res.svg);
            setRenderErr("");
            setChunkStale(false);
          }
        } catch (err: unknown) {
          // Clean up any detached error container Mermaid may leave in DOM.
          const stray = document.getElementById(`d${renderId}`) || document.getElementById(renderId);
          if (stray) stray.remove();
          if (!cancelled) {
            setChunkStale(isChunkLoadError(err));
            setRenderErr(err instanceof Error ? err.message : "图表语法解析失败");
          }
        }
      });
    }, 100);

    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [code, theme, reactId]);

  const handleCopy = () => {
    void copyText(code);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  };

  const handleDownloadSvg = () => {
    if (!svg) return;
    const blob = new Blob([svg], { type: "image/svg+xml;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "axon-diagram.svg";
    a.click();
    URL.revokeObjectURL(url);
  };

  const showingDiagram = Boolean(svg) && !showSource;

  return (
    <>
      <div className="md-mermaid-block">
        <div className="md-code-header">
          <span className="md-mermaid-label">
            <span>mermaid</span>
            {chunkStale && !svg ? (
              <em className="md-mermaid-hint">界面已更新</em>
            ) : (
              renderErr && !svg && <em className="md-mermaid-hint">源码回退</em>
            )}
          </span>
          <div className="md-code-actions">
            {chunkStale && !svg && (
              <button
                type="button"
                className="md-copy-btn"
                onClick={() => window.location.reload()}
                title="检测到服务端已升级，刷新页面即可重新渲染 Mermaid 图表"
              >
                <RefreshCw size={12} />
                <span>刷新渲染</span>
              </button>
            )}
            {svg && (
              <>
                <button
                  type="button"
                  className="md-copy-btn"
                  onClick={() => setShowSource((v) => !v)}
                  title={showSource ? "切换为图表视图" : "查看 Mermaid 源码"}
                >
                  {showSource ? <Eye size={12} /> : <Code2 size={12} />}
                  <span>{showSource ? "图表" : "源码"}</span>
                </button>
                <button
                  type="button"
                  className="md-copy-btn"
                  onClick={() => {
                    setZoom(1);
                    setLightbox(true);
                  }}
                  title="放大查看图表"
                >
                  <Maximize2 size={12} />
                  <span>放大</span>
                </button>
                <button
                  type="button"
                  className="md-copy-btn"
                  onClick={handleDownloadSvg}
                  title="导出 SVG 图片"
                >
                  <Download size={12} />
                </button>
              </>
            )}
            <button type="button" className="md-copy-btn" onClick={handleCopy}>
              {copied ? <Check size={13} /> : <Copy size={13} />}
              <span>{copied ? "已复制" : "复制"}</span>
            </button>
          </div>
        </div>

        {showingDiagram ? (
          <div
            className="md-mermaid-canvas"
            // Mermaid rendered with securityLevel: "strict"
            dangerouslySetInnerHTML={{ __html: svg }}
          />
        ) : (
          <pre className="md-mermaid-src">
            <code>{code}</code>
          </pre>
        )}
      </div>

      {lightbox && svg && (
        <div className="modal-backdrop" onClick={() => setLightbox(false)}>
          <div className="md-mermaid-lightbox" onClick={(e) => e.stopPropagation()}>
            <div className="md-mermaid-lightbox-bar">
              <strong>Mermaid 图表预览</strong>
              <div className="md-mermaid-lightbox-tools">
                <button
                  type="button"
                  className="icon-btn"
                  onClick={() => setZoom((z) => Math.max(0.5, Number((z - 0.2).toFixed(2))))}
                  title="缩小"
                >
                  <ZoomOut size={15} />
                </button>
                <span className="md-mermaid-zoom-label">{Math.round(zoom * 100)}%</span>
                <button
                  type="button"
                  className="icon-btn"
                  onClick={() => setZoom((z) => Math.min(2.5, Number((z + 0.2).toFixed(2))))}
                  title="放大"
                >
                  <ZoomIn size={15} />
                </button>
                <button type="button" className="btn ghost xs" onClick={handleDownloadSvg}>
                  <Download size={12} />
                  <span>导出 SVG</span>
                </button>
                <button type="button" className="icon-btn" onClick={() => setLightbox(false)}>
                  <X size={16} />
                </button>
              </div>
            </div>
            <div className="md-mermaid-lightbox-body">
              <div
                className="md-mermaid-lightbox-stage"
                style={{ transform: `scale(${zoom})` }}
                dangerouslySetInnerHTML={{ __html: svg }}
              />
            </div>
          </div>
        </div>
      )}
    </>
  );
}
