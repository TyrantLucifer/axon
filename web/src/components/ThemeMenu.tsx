import { useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { Check, ChevronDown, Palette } from "lucide-react";
import { syncDocumentThemeMeta } from "../utils/pwa";

export type ThemeId =
  | "agy-light"
  | "paper-light"
  | "mist-light"
  | "agy-dark"
  | "midnight-dark";

export interface ThemePreset {
  id: ThemeId;
  name: string;
  desc: string;
  mode: "light" | "dark";
  swatches: [string, string, string]; // [bg, surface, accent]
}

export const THEME_PRESETS: ThemePreset[] = [
  {
    id: "agy-light",
    name: "极简纯白",
    desc: "Antigravity 风格 · 纯白无噪点、克制黑白灰",
    mode: "light",
    swatches: ["#ffffff", "#f4f4f6", "#18181b"],
  },
  {
    id: "paper-light",
    name: "温润纸白",
    desc: "米白护眼纸感 · 柔和暖调",
    mode: "light",
    swatches: ["#f6f5f1", "#ffffff", "#2563eb"],
  },
  {
    id: "mist-light",
    name: "浅雾蓝灰",
    desc: "Linear 风格 · 清冷浅灰蓝与靛蓝点缀",
    mode: "light",
    swatches: ["#f8fafc", "#ffffff", "#4f46e5"],
  },
  {
    id: "agy-dark",
    name: "极简暗夜",
    desc: "纯正中性炭黑 · 沉浸低干扰",
    mode: "dark",
    swatches: ["#0d0e11", "#181a20", "#f4f4f5"],
  },
  {
    id: "midnight-dark",
    name: "深邃夜蓝",
    desc: "柔和石板夜蓝 · 经典研发暗色",
    mode: "dark",
    swatches: ["#111318", "#181c25", "#639bff"],
  },
];

export function isDarkTheme(id: ThemeId): boolean {
  return id === "agy-dark" || id === "midnight-dark";
}

export function normalizeThemeId(raw: string | null): ThemeId {
  switch (raw) {
    case "agy-light":
    case "paper-light":
    case "mist-light":
    case "agy-dark":
    case "midnight-dark":
      return raw;
    case "dark":
      return "agy-dark";
    case "light":
    default:
      return "agy-light";
  }
}

export function applyDocumentTheme(raw: string | null): ThemeId {
  const id = normalizeThemeId(raw);
  if (typeof document !== "undefined") {
    const mode = isDarkTheme(id) ? "dark" : "light";
    const root = document.documentElement;
    root.setAttribute("data-theme", id);
    root.setAttribute("data-theme-mode", mode);
    root.style.colorScheme = mode;
    syncDocumentThemeMeta(id);
  }
  return id;
}

export function ThemeMenu({
  value,
  onChange,
}: {
  value: ThemeId;
  onChange: (next: ThemeId) => void;
}) {
  const [open, setOpen] = useState(false);
  const [popoverStyle, setPopoverStyle] = useState<CSSProperties | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const popoverRef = useRef<HTMLDivElement | null>(null);

  const updatePosition = useCallback(() => {
    const trigger = triggerRef.current;
    if (!trigger) return;
    const rect = trigger.getBoundingClientRect();
    const viewportW = window.innerWidth;
    const viewportH = window.innerHeight;
    if (rect.bottom < 0 || rect.top > viewportH || rect.right < 0 || rect.left > viewportW) {
      setOpen(false);
      return;
    }
    const pad = 8;
    const gap = 8;
    const menuWidth = Math.min(276, viewportW - pad * 2);
    const estHeight = Math.min(420, popoverRef.current?.offsetHeight || 400);

    let left = rect.right - menuWidth;
    if (left < pad) left = Math.min(rect.left, viewportW - menuWidth - pad);
    left = Math.max(pad, Math.min(left, viewportW - menuWidth - pad));

    const spaceBelow = viewportH - rect.bottom - gap - pad;
    const spaceAbove = rect.top - gap - pad;
    const openUp = spaceBelow < Math.min(estHeight, 320) && spaceAbove > spaceBelow;
    const maxHeight = Math.max(160, Math.min(440, openUp ? spaceAbove : spaceBelow));

    if (openUp) {
      setPopoverStyle({
        position: "fixed",
        left,
        bottom: Math.max(pad, viewportH - rect.top + gap),
        width: menuWidth,
        maxHeight,
        overflowY: "auto",
        zIndex: 1200,
      });
    } else {
      setPopoverStyle({
        position: "fixed",
        left,
        top: Math.max(pad, rect.bottom + gap),
        width: menuWidth,
        maxHeight,
        overflowY: "auto",
        zIndex: 1200,
      });
    }
  }, []);

  useLayoutEffect(() => {
    if (!open) return;
    updatePosition();
  }, [open, updatePosition]);

  useEffect(() => {
    if (!open) return;
    const onDocClick = (e: MouseEvent) => {
      const target = e.target as Node;
      if (
        triggerRef.current?.contains(target) ||
        popoverRef.current?.contains(target)
      ) {
        return;
      }
      setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        setOpen(false);
        triggerRef.current?.focus();
      }
    };
    const onScroll = (e: Event) => {
      if (e.target instanceof Node && popoverRef.current?.contains(e.target)) {
        return;
      }
      updatePosition();
    };
    const onResize = () => updatePosition();
    document.addEventListener("mousedown", onDocClick);
    window.addEventListener("keydown", onKey, true);
    window.addEventListener("resize", onResize);
    window.addEventListener("scroll", onScroll, true);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      window.removeEventListener("keydown", onKey, true);
      window.removeEventListener("resize", onResize);
      window.removeEventListener("scroll", onScroll, true);
    };
  }, [open, updatePosition]);

  const active = THEME_PRESETS.find((t) => t.id === value) ?? THEME_PRESETS[0];
  const lightThemes = THEME_PRESETS.filter((t) => t.mode === "light");
  const darkThemes = THEME_PRESETS.filter((t) => t.mode === "dark");

  const renderOption = (preset: ThemePreset) => {
    const selected = preset.id === value;
    return (
      <button
        key={preset.id}
        type="button"
        role="menuitemradio"
        aria-checked={selected}
        className={`theme-option ${selected ? "active" : ""}`}
        onClick={() => {
          onChange(preset.id);
          setOpen(false);
        }}
      >
        <span className="theme-swatches" aria-hidden="true">
          <span style={{ background: preset.swatches[0] }} />
          <span style={{ background: preset.swatches[1] }} />
          <span style={{ background: preset.swatches[2] }} />
        </span>
        <span className="theme-option-text">
          <strong>{preset.name}</strong>
          <span>{preset.desc}</span>
        </span>
        {selected && <Check size={14} className="theme-check" />}
      </button>
    );
  };

  return (
    <div className="theme-menu-wrap">
      <button
        ref={triggerRef}
        type="button"
        className={`ax-btn ax-btn-sm theme-menu-trigger ${open ? "open" : ""}`}
        onClick={() => setOpen((v) => !v)}
        title={`切换外观主题（当前：${active.name}）`}
        aria-label="切换外观主题"
        aria-haspopup="menu"
        aria-expanded={open}
      >
        <Palette size={14} />
        <span>{active.name}</span>
        <ChevronDown size={13} className={`engine-caret ${open ? "open" : ""}`} />
      </button>

      {open &&
        popoverStyle &&
        createPortal(
          <div
            ref={popoverRef}
            className="theme-popover theme-popover-portal"
            style={popoverStyle}
            role="menu"
            aria-label="选择外观主题"
          >
            <div className="theme-popover-head">
              <span>外观主题</span>
              <em>{active.name}</em>
            </div>

            <div className="theme-group-label">浅色</div>
            {lightThemes.map(renderOption)}

            <div className="theme-group-label">深色</div>
            {darkThemes.map(renderOption)}
          </div>,
          document.body
        )}
    </div>
  );
}
