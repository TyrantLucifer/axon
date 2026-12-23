import React, { useEffect } from "react";
import { X } from "lucide-react";

interface BottomSheetProps {
  open: boolean;
  onClose: () => void;
  title?: string;
  subtitle?: string;
  children: React.ReactNode;
}

export function BottomSheet({
  open,
  onClose,
  title,
  subtitle,
  children,
}: BottomSheetProps) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!open) return null;

  return (
    <div className="ax-sheet-backdrop" onClick={onClose} role="dialog" aria-modal="true">
      <div className="ax-sheet-panel" onClick={(e) => e.stopPropagation()}>
        <div className="ax-sheet-handle" />
        {(title || subtitle) && (
          <div className="ax-sheet-header">
            <div>
              {title && <div className="ax-sheet-title">{title}</div>}
              {subtitle && <div className="ax-sheet-subtitle">{subtitle}</div>}
            </div>
            <button
              type="button"
              className="ax-icon-btn"
              onClick={onClose}
              aria-label="关闭"
            >
              <X size={16} />
            </button>
          </div>
        )}
        <div className="ax-sheet-body">{children}</div>
      </div>
    </div>
  );
}
