export type InstallPlatform = "ios-safari" | "macos-safari" | "chromium" | "other";

export const PWA_INSTALL_DISMISS_KEY = "axon:pwa-install-dismissed-at";
export const PWA_INSTALL_DISMISS_TTL_MS = 14 * 24 * 60 * 60 * 1000;

export const THEME_COLOR_MAP: Record<string, string> = {
  "agy-light": "#ffffff",
  "paper-light": "#f6f5f1",
  "mist-light": "#f8fafc",
  "agy-dark": "#111318",
  "midnight-dark": "#111318",
};

export interface BeforeInstallPromptEvent extends Event {
  readonly platforms: string[];
  readonly userChoice: Promise<{
    outcome: "accepted" | "dismissed";
    platform: string;
  }>;
  prompt(): Promise<void>;
}

export interface BadgingNavigatorLike {
  setAppBadge?: (contents?: number) => Promise<void>;
  clearAppBadge?: () => Promise<void>;
}

export interface StandaloneWindowLike {
  matchMedia?: (query: string) => { matches: boolean };
  navigator?: Navigator | { standalone?: boolean };
}

export interface SecureContextWindowLike {
  isSecureContext?: boolean;
  location?: { protocol?: string; hostname?: string };
}

export function resolveThemeColor(themeId: string | null | undefined): string {
  const normalized =
    themeId === "dark" ? "agy-dark" : themeId === "light" ? "agy-light" : themeId || "agy-light";
  return THEME_COLOR_MAP[normalized] ?? "#ffffff";
}

export function resolveAppleStatusBarStyle(themeId: string | null | undefined): "default" | "black" {
  const normalized =
    themeId === "dark" ? "agy-dark" : themeId === "light" ? "agy-light" : themeId || "agy-light";
  return normalized === "agy-dark" || normalized === "midnight-dark" ? "black" : "default";
}

/**
 * Keeps browser/PWA titlebar and iOS status bar meta tags synced with the active Axon theme.
 */
export function syncDocumentThemeMeta(themeId: string | null | undefined): void {
  if (typeof document === "undefined") return;
  const color = resolveThemeColor(themeId);
  let themeMeta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]');
  if (!themeMeta) {
    themeMeta = document.createElement("meta");
    themeMeta.name = "theme-color";
    document.head.appendChild(themeMeta);
  }
  themeMeta.content = color;

  const iosBar = document.querySelector<HTMLMetaElement>(
    'meta[name="apple-mobile-web-app-status-bar-style"]'
  );
  if (iosBar) {
    iosBar.content = resolveAppleStatusBarStyle(themeId);
  }
}

/**
 * Returns true when the app is currently running inside an installed PWA window.
 */
export function detectStandaloneMode(
  win: StandaloneWindowLike | undefined = typeof window !== "undefined" ? window : undefined
): boolean {
  if (!win) return false;
  const nav = win.navigator as { standalone?: boolean } | undefined;
  if (nav?.standalone === true) return true;
  if (typeof win.matchMedia === "function") {
    try {
      if (win.matchMedia("(display-mode: standalone)").matches) return true;
      if (win.matchMedia("(display-mode: minimal-ui)").matches) return true;
      if (win.matchMedia("(display-mode: window-controls-overlay)").matches) return true;
    } catch {
      // ignore unsupported media queries
    }
  }
  return false;
}

/**
 * Detects whether the current origin satisfies browser Secure Context rules for SW & PWA install.
 */
export function isSecurePwaContext(
  win: SecureContextWindowLike | undefined = typeof window !== "undefined" ? window : undefined
): boolean {
  if (!win) return false;
  if (win.isSecureContext === true) return true;
  const protocol = win.location?.protocol?.toLowerCase() ?? "";
  const host = (win.location?.hostname ?? "").toLowerCase();
  if (protocol === "https:") return true;
  return host === "localhost" || host === "127.0.0.1" || host === "::1" || host === "[::1]";
}

/**
 * Classifies the host platform for accurate manual PWA installation guidance.
 */
export function detectInstallPlatform(
  userAgent: string = typeof navigator !== "undefined" ? navigator.userAgent : "",
  maxTouchPoints: number = typeof navigator !== "undefined" ? navigator.maxTouchPoints ?? 0 : 0
): InstallPlatform {
  const ua = userAgent || "";
  const isIOSDevice =
    /iPad|iPhone|iPod/i.test(ua) || (/Macintosh/i.test(ua) && maxTouchPoints > 1);
  if (isIOSDevice) {
    return "ios-safari";
  }
  const isChromium = /Chrome|Chromium|Edg|CriOS|Brave|Opera|OPR/i.test(ua);
  if (isChromium) {
    return "chromium";
  }
  if (/Macintosh/i.test(ua) && /Safari/i.test(ua)) {
    return "macos-safari";
  }
  return "other";
}

/**
 * Updates the installed PWA icon unread badge when supported by the OS/browser.
 */
export function syncAppBadge(
  unreadCount: number,
  nav: BadgingNavigatorLike | undefined = typeof navigator !== "undefined"
    ? (navigator as unknown as BadgingNavigatorLike)
    : undefined
): boolean {
  if (!nav) return false;
  const safeCount = Number.isFinite(unreadCount) ? Math.max(0, Math.floor(unreadCount)) : 0;
  try {
    if (safeCount > 0 && typeof nav.setAppBadge === "function") {
      void Promise.resolve(nav.setAppBadge(safeCount)).catch(() => {});
      return true;
    }
    if (safeCount === 0 && typeof nav.clearAppBadge === "function") {
      void Promise.resolve(nav.clearAppBadge()).catch(() => {});
      return true;
    }
  } catch {
    return false;
  }
  return false;
}

export function isInstallBannerDismissed(
  storage: Pick<Storage, "getItem"> | null | undefined = typeof window !== "undefined"
    ? safeLocalStorage()
    : null,
  now: number = Date.now(),
  ttlMs: number = PWA_INSTALL_DISMISS_TTL_MS
): boolean {
  if (!storage) return false;
  try {
    const raw = storage.getItem(PWA_INSTALL_DISMISS_KEY);
    if (!raw) return false;
    const ts = Number(raw);
    return Number.isFinite(ts) && ts > 0 && now - ts < ttlMs;
  } catch {
    return false;
  }
}

export function dismissInstallBanner(
  storage: Pick<Storage, "setItem"> | null | undefined = typeof window !== "undefined"
    ? safeLocalStorage()
    : null,
  now: number = Date.now()
): void {
  if (!storage) return;
  try {
    storage.setItem(PWA_INSTALL_DISMISS_KEY, String(now));
  } catch {
    // ignore storage errors
  }
}

function safeLocalStorage(): Storage | null {
  try {
    return typeof window !== "undefined" ? window.localStorage : null;
  } catch {
    return null;
  }
}
