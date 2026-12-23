import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { Check, ChevronDown, Plus, Search, X } from "lucide-react";

export interface SelectOption {
  value: string;
  label: string;
  desc?: string;
  badge?: string | number;
  dotClass?: string;
  icon?: ReactNode;
}

interface Props {
  value: string;
  options: SelectOption[];
  placeholder?: string;
  menuTitle?: string;
  searchPlaceholder?: string;
  triggerLabel?: string;
  variant?: "default" | "compact" | "subtle";
  align?: "left" | "right";
  direction?: "down" | "up";
  leadingIcon?: ReactNode;
  title?: string;
  ariaLabel?: string;
  disabled?: boolean;
  fullWidth?: boolean;
  minMenuWidth?: number;
  allowCustom?: boolean;
  customOptionLabel?: (query: string) => string;
  onOpen?: () => void;
  onChange: (value: string) => void;
}

const MAX_RENDERED_OPTIONS = 80;

export function SelectMenu({
  value,
  options: allOptions,
  searchPlaceholder,
  triggerLabel,
  placeholder = "请选择...",
  menuTitle,
  variant = "default",
  align = "left",
  direction = "down",
  leadingIcon,
  title,
  ariaLabel,
  disabled = false,
  fullWidth,
  minMenuWidth,
  allowCustom = false,
  customOptionLabel,
  onOpen,
  onChange,
}: Props) {
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const options = useMemo<SelectOption[]>(() => {
    const trimmed = search.trim();
    const q = trimmed.toLowerCase();
    const filtered = q
      ? allOptions.filter(
          (opt) =>
            opt.label.toLowerCase().includes(q) ||
            opt.value.toLowerCase().includes(q) ||
            (opt.desc ? opt.desc.toLowerCase().includes(q) : false)
        )
      : allOptions;
    if (allowCustom && trimmed) {
      const exactMatch = allOptions.some((opt) => opt.value === trimmed);
      if (!exactMatch) {
        return [
          ...filtered,
          {
            value: trimmed,
            label: customOptionLabel ? customOptionLabel(trimmed) : `使用自定义：${trimmed}`,
            desc: "手动输入（不在当前候选列表中）",
            badge: "自定义",
            icon: <Plus size={12} />,
          },
        ];
      }
    }
    return filtered;
  }, [search, allOptions, allowCustom, customOptionLabel]);
  const visibleOptions = useMemo(
    () => (options.length > MAX_RENDERED_OPTIONS ? options.slice(0, MAX_RENDERED_OPTIONS) : options),
    [options]
  );
  const hiddenCount = options.length - visibleOptions.length;
  const [highlightIdx, setHighlightIdx] = useState(-1);
  const [popoverStyle, setPopoverStyle] = useState<CSSProperties | null>(null);
  const [resolvedDir, setResolvedDir] = useState<"down" | "up">(direction);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const popoverRef = useRef<HTMLDivElement | null>(null);
  const optionRefs = useRef<Array<HTMLButtonElement | null>>([]);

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
    const gap = 6;
    const pad = 8;

    const defaultMinW = variant === "default" ? Math.max(rect.width, 200) : Math.max(rect.width, 188);
    const desiredMinW = minMenuWidth ? Math.max(rect.width, minMenuWidth) : defaultMinW;
    const maxW = Math.min(Math.max(rect.width, minMenuWidth ?? 0, 420), viewportW - pad * 2);
    const width = Math.min(Math.max(rect.width, desiredMinW), maxW);

    let left = align === "right" ? rect.right - width : rect.left;
    left = Math.max(pad, Math.min(left, viewportW - width - pad));

    const searchExtra = searchPlaceholder ? 42 : 0;
    const measuredH =
      popoverRef.current?.offsetHeight ||
      Math.min(340, options.length * 42 + (menuTitle ? 42 : 16) + searchExtra);
    const spaceBelow = viewportH - rect.bottom - gap - pad;
    const spaceAbove = rect.top - gap - pad;

    let openUp = direction === "up";
    if (!openUp && spaceBelow < Math.min(measuredH, 220) && spaceAbove > spaceBelow) {
      openUp = true;
    } else if (openUp && spaceAbove < Math.min(measuredH, 220) && spaceBelow > spaceAbove) {
      openUp = false;
    }

    const maxHeight = Math.max(120, Math.min(320, openUp ? spaceAbove : spaceBelow));
    setResolvedDir(openUp ? "up" : "down");

    if (openUp) {
      setPopoverStyle({
        position: "fixed",
        left,
        bottom: Math.max(pad, viewportH - rect.top + gap),
        width,
        maxHeight,
        zIndex: 1200,
      });
    } else {
      setPopoverStyle({
        position: "fixed",
        left,
        top: Math.max(pad, rect.bottom + gap),
        width,
        maxHeight,
        zIndex: 1200,
      });
    }
  }, [align, direction, menuTitle, minMenuWidth, options.length, searchPlaceholder, variant]);

  useLayoutEffect(() => {
    if (!open) return;
    updatePosition();
  }, [open, updatePosition]);

  useEffect(() => {
    if (!open) return;
    const idx = visibleOptions.findIndex((o) => o.value === value);
    setHighlightIdx(idx >= 0 ? idx : visibleOptions.length > 0 ? 0 : -1);
  }, [open, visibleOptions, value]);

  useEffect(() => {
    if (!open || highlightIdx < 0) return;
    optionRefs.current[highlightIdx]?.scrollIntoView({ block: "nearest" });
  }, [open, highlightIdx]);

  useEffect(() => {
    if (disabled && open) {
      setOpen(false);
    }
  }, [disabled, open]);

  useEffect(() => {
    optionRefs.current.length = visibleOptions.length;
  }, [visibleOptions.length]);

  useEffect(() => {
    if (!open) return;
    const onDocClick = (e: MouseEvent) => {
      const target = e.target as Node;
      if (
        wrapRef.current?.contains(target) ||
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

  useEffect(() => {
    if (!open) setSearch("");
  }, [open]);

  const current = allOptions.find((o) => o.value === value);
  const hasCustomValue = Boolean(allowCustom && value && !current);

  const toggleOpen = () => {
    if (disabled) return;
    setOpen((v) => {
      const next = !v;
      if (next && onOpen) onOpen();
      return next;
    });
  };

  const handleKeyDown = (e: ReactKeyboardEvent<HTMLButtonElement | HTMLInputElement>) => {
    if (disabled || e.nativeEvent.isComposing) return;
    if (e.target instanceof HTMLInputElement && !["ArrowDown", "ArrowUp", "Enter", "Tab"].includes(e.key)) return;
    if (!open) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        toggleOpen();
      }
      return;
    }
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setHighlightIdx((i) => (visibleOptions.length === 0 ? -1 : (i + 1) % visibleOptions.length));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setHighlightIdx((i) =>
        visibleOptions.length === 0 ? -1 : (i - 1 + visibleOptions.length) % visibleOptions.length
      );
    } else if (e.key === "Home") {
      e.preventDefault();
      if (visibleOptions.length > 0) setHighlightIdx(0);
    } else if (e.key === "End") {
      e.preventDefault();
      if (visibleOptions.length > 0) setHighlightIdx(visibleOptions.length - 1);
    } else if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      const picked = visibleOptions[highlightIdx];
      if (picked) {
        setOpen(false);
        onChange(picked.value);
        triggerRef.current?.focus();
      }
    } else if (e.key === "Tab") {
      setOpen(false);
    }
  };

  const widthClass = fullWidth ? "full-width" : "";

  return (
    <div className={`select-menu ${variant} ${widthClass}`} ref={wrapRef}>
      <button
        ref={triggerRef}
        type="button"
        disabled={disabled}
        className={`select-menu-trigger ${variant} ${widthClass} ${open ? "open" : ""}`}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-label={ariaLabel}
        title={title}
        onClick={toggleOpen}
        onKeyDown={handleKeyDown}
      >
        <span className="select-menu-trigger-left">
          {current?.dotClass ? (
            <span className={`engine-dot ${current.dotClass}`} />
          ) : current?.icon ? (
            <span className="select-menu-icon">{current.icon}</span>
          ) : leadingIcon ? (
            <span className="select-menu-icon">{leadingIcon}</span>
          ) : null}
          <span className={`select-menu-value ${!current && !hasCustomValue && !triggerLabel ? "placeholder" : ""}`}>
            {triggerLabel ?? current?.label ?? (hasCustomValue ? value : placeholder)}
          </span>
        </span>
        <span className="select-menu-trigger-right">
          {!triggerLabel && current?.badge !== undefined && current.badge !== "" && (
            <span className="select-menu-trigger-badge">{current.badge}</span>
          )}
          {!triggerLabel && hasCustomValue && (
            <span className="select-menu-trigger-badge">自定义</span>
          )}
          <ChevronDown size={13} className={`engine-caret ${open ? "open" : ""}`} />
        </span>
      </button>

      {open &&
        popoverStyle &&
        createPortal(
          <div
            ref={popoverRef}
            className={`select-menu-popover select-menu-popover-portal dir-${resolvedDir} ${variant}`}
            style={popoverStyle}
          >
            {menuTitle && <div className="engine-popover-head">{menuTitle}</div>}
            {searchPlaceholder && (
              <div className="select-menu-search">
                <Search size={13} className="select-menu-search-icon" />
                <input
                  autoFocus
                  className="select-menu-search-input"
                  placeholder={searchPlaceholder}
                  aria-label={searchPlaceholder}
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  onKeyDown={handleKeyDown}
                />
                {search && (
                  <button
                    type="button"
                    className="select-menu-search-clear"
                    aria-label="清空搜索"
                    onClick={() => setSearch("")}
                  >
                    <X size={12} />
                  </button>
                )}
              </div>
            )}
            <div className="select-menu-list" role="listbox" aria-label={ariaLabel || menuTitle || placeholder}>
              {searchPlaceholder && !options.length && (
                <div className="engine-popover-head">{search ? "无匹配项" : "暂无可选项"}</div>
              )}
              {visibleOptions.map((opt, idx) => {
                const active = opt.value === value;
                const highlighted = idx === highlightIdx;
                return (
                  <button
                    key={opt.value}
                    ref={(el) => {
                      optionRefs.current[idx] = el;
                    }}
                    type="button"
                    role="option"
                    aria-selected={active}
                    className={`engine-option ${active ? "active" : ""} ${
                      highlighted ? "highlighted" : ""
                    }`}
                    onMouseEnter={() => setHighlightIdx(idx)}
                    onClick={() => {
                      setOpen(false);
                      onChange(opt.value);
                      triggerRef.current?.focus();
                    }}
                  >
                    {opt.dotClass ? (
                      <span className={`engine-dot ${opt.dotClass}`} />
                    ) : opt.icon ? (
                      <span className="select-menu-icon">{opt.icon}</span>
                    ) : null}
                    <span className="engine-option-text">
                      <span className="engine-option-label">{opt.label}</span>
                      {opt.desc && <span className="engine-option-desc">{opt.desc}</span>}
                    </span>
                    {opt.badge !== undefined && opt.badge !== "" && (
                      <span className="select-menu-opt-badge">{opt.badge}</span>
                    )}
                    {active && <Check size={14} className="engine-option-check" />}
                  </button>
                );
              })}
              {hiddenCount > 0 && (
                <div className="engine-popover-head">
                  还有 {hiddenCount} 项未展开，输入关键词快速筛选...
                </div>
              )}
            </div>
          </div>,
          document.body
        )}
    </div>
  );
}
