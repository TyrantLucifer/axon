import { create } from "zustand";
import { syncDocumentThemeMeta } from "../utils/pwa";

export type Pillar = "workspace" | "inbox" | "todos" | "memory" | "settings";
export type MemoryTab = "vault" | "history" | "schedules";
export type SettingsSection =
  | "routing"
  | "usage"
  | "feishu"
  | "infra"
  | "extensions"
  | "backup"
  | "system";

export type RightDrawerKind =
  | null
  | "files"
  | "diff"
  | "terminal"
  | "project"
  | "notebook"
  | "subagent";

export type MobileSheetKind = null | "sessions" | "engine" | "actions";

interface UIState {
  selectedSessionId: string;
  selectedProjectId: string;
  memoryTab: MemoryTab;
  settingsSection: SettingsSection;
  rightDrawer: RightDrawerKind;
  previewFilePath: string | null;
  mobileSheet: MobileSheetKind;
  commandPaletteOpen: boolean;
  sidebarCollapsed: boolean;
  theme: string;

  setSelectedSessionId: (id: string) => void;
  setSelectedProjectId: (id: string) => void;
  setMemoryTab: (tab: MemoryTab) => void;
  setSettingsSection: (sec: SettingsSection) => void;
  setRightDrawer: (drawer: RightDrawerKind) => void;
  openFilePreview: (path: string) => void;
  closeFilePreview: () => void;
  openSubagentDrawer: () => void;
  closeSubagentDrawer: () => void;
  setMobileSheet: (sheet: MobileSheetKind) => void;
  setCommandPaletteOpen: (open: boolean) => void;
  toggleCommandPalette: () => void;
  setSidebarCollapsed: (collapsed: boolean) => void;
  toggleSidebarCollapsed: () => void;
  setTheme: (theme: string) => void;
}

const initialTheme = (() => {
  if (typeof window === "undefined") return "agy-light";
  return localStorage.getItem("axon-theme") || "agy-light";
})();

const initialSidebarCollapsed = (() => {
  if (typeof window === "undefined") return false;
  return localStorage.getItem("axon-sidebar-collapsed") === "1";
})();

const initialSessionId = (() => {
  if (typeof window === "undefined") return "";
  try {
    return new URLSearchParams(window.location.search).get("session")?.trim() || "";
  } catch {
    return "";
  }
})();

export const useUIStore = create<UIState>((set) => ({
  selectedSessionId: initialSessionId,
  selectedProjectId: "",
  memoryTab: "vault",
  settingsSection: "routing",
  rightDrawer: null,
  previewFilePath: null,
  mobileSheet: null,
  commandPaletteOpen: false,
  sidebarCollapsed: initialSidebarCollapsed,
  theme: initialTheme,

  setSelectedSessionId: (id) => set({ selectedSessionId: id }),
  setSelectedProjectId: (id) => set({ selectedProjectId: id }),
  setMemoryTab: (tab) => set({ memoryTab: tab }),
  setSettingsSection: (sec) => set({ settingsSection: sec }),
  setRightDrawer: (drawer) =>
    set((s) => ({
      rightDrawer: s.rightDrawer === drawer ? null : drawer,
      previewFilePath: drawer === "files" ? s.previewFilePath : null,
    })),
  openFilePreview: (path) =>
    set({ rightDrawer: "files", previewFilePath: path }),
  closeFilePreview: () =>
    set({ rightDrawer: null, previewFilePath: null }),
  openSubagentDrawer: () =>
    set({ rightDrawer: "subagent", previewFilePath: null }),
  closeSubagentDrawer: () =>
    set((s) => (s.rightDrawer === "subagent" ? { rightDrawer: null } : s)),
  setMobileSheet: (sheet) => set({ mobileSheet: sheet }),
  setCommandPaletteOpen: (open) => set({ commandPaletteOpen: open }),
  toggleCommandPalette: () =>
    set((s) => ({ commandPaletteOpen: !s.commandPaletteOpen })),
  setSidebarCollapsed: (collapsed) => {
    if (typeof window !== "undefined") {
      localStorage.setItem("axon-sidebar-collapsed", collapsed ? "1" : "0");
    }
    set({ sidebarCollapsed: collapsed });
  },
  toggleSidebarCollapsed: () =>
    set((s) => {
      const next = !s.sidebarCollapsed;
      if (typeof window !== "undefined") {
        localStorage.setItem("axon-sidebar-collapsed", next ? "1" : "0");
      }
      return { sidebarCollapsed: next };
    }),
  setTheme: (theme) => {
    if (typeof window !== "undefined") {
      localStorage.setItem("axon-theme", theme);
      const isDark = theme === "agy-dark" || theme === "midnight-dark" || theme === "dark";
      const normalized = theme === "dark" ? "agy-dark" : theme === "light" ? "agy-light" : theme;
      document.documentElement.setAttribute("data-theme", normalized);
      document.documentElement.setAttribute("data-theme-mode", isDark ? "dark" : "light");
      document.documentElement.style.colorScheme = isDark ? "dark" : "light";
      syncDocumentThemeMeta(normalized);
    }
    set({ theme });
  },
}));
