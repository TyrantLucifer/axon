import { create } from "zustand";
import { withBasePath } from "../utils/basePath";
import {
  detectInstallPlatform,
  detectStandaloneMode,
  dismissInstallBanner,
  isInstallBannerDismissed,
  isSecurePwaContext,
  type BeforeInstallPromptEvent,
  type InstallPlatform,
} from "../utils/pwa";

export type ServiceWorkerState =
  | "unsupported"
  | "insecure"
  | "idle"
  | "registering"
  | "active"
  | "waiting"
  | "error";

export type InstallPromptOutcome = "accepted" | "dismissed" | "unavailable";

interface PwaState {
  isStandalone: boolean;
  isSecureContext: boolean;
  isOnline: boolean;
  platform: InstallPlatform;
  canPromptInstall: boolean;
  installed: boolean;
  bannerDismissed: boolean;
  swState: ServiceWorkerState;
  swError: string;
  updateAvailable: boolean;
  updateDismissed: boolean;
  daemonVersionChanged: boolean;
  checkingUpdate: boolean;
  clearingCache: boolean;

  promptInstall: () => Promise<InstallPromptOutcome>;
  dismissBanner: () => void;
  dismissUpdateNotice: () => void;
  markDaemonVersionChanged: () => void;
  checkForUpdates: () => Promise<"updated" | "up-to-date" | "unavailable">;
  applyUpdate: () => Promise<void>;
  clearAppCaches: () => Promise<boolean>;
}

let deferredInstallEvent: BeforeInstallPromptEvent | null = null;
let swRegistration: ServiceWorkerRegistration | null = null;
let lifecycleInitialized = false;

export const usePwaStore = create<PwaState>((set, get) => ({
  isStandalone: detectStandaloneMode(),
  isSecureContext: isSecurePwaContext(),
  isOnline: typeof navigator !== "undefined" ? navigator.onLine !== false : true,
  platform: detectInstallPlatform(),
  canPromptInstall: false,
  installed: detectStandaloneMode(),
  bannerDismissed: isInstallBannerDismissed(),
  swState:
    typeof navigator === "undefined" || !("serviceWorker" in navigator)
      ? "unsupported"
      : !isSecurePwaContext()
      ? "insecure"
      : "idle",
  swError: "",
  updateAvailable: false,
  updateDismissed: false,
  daemonVersionChanged: false,
  checkingUpdate: false,
  clearingCache: false,

  promptInstall: async () => {
    const evt = deferredInstallEvent;
    if (!evt) return "unavailable";
    try {
      await evt.prompt();
      const choice = await evt.userChoice;
      deferredInstallEvent = null;
      if (choice.outcome === "accepted") {
        set({
          canPromptInstall: false,
          installed: true,
        });
        return "accepted";
      }
      set({ canPromptInstall: false });
      return "dismissed";
    } catch {
      deferredInstallEvent = null;
      set({ canPromptInstall: false });
      return "unavailable";
    }
  },

  dismissBanner: () => {
    dismissInstallBanner();
    set({ bannerDismissed: true });
  },

  dismissUpdateNotice: () => {
    set({ updateDismissed: true });
  },

  markDaemonVersionChanged: () => {
    set({
      daemonVersionChanged: true,
      updateAvailable: true,
      updateDismissed: false,
    });
  },

  checkForUpdates: async () => {
    if (!swRegistration) return "unavailable";
    set({ checkingUpdate: true });
    try {
      await swRegistration.update();
      if (swRegistration.waiting || swRegistration.installing) {
        set({
          swState: swRegistration.waiting ? "waiting" : get().swState,
          updateAvailable: true,
          updateDismissed: false,
        });
        return "updated";
      }
      return "up-to-date";
    } catch {
      return "unavailable";
    } finally {
      set({ checkingUpdate: false });
    }
  },

  applyUpdate: async () => {
    const waiting = swRegistration?.waiting;
    if (waiting && typeof navigator !== "undefined" && "serviceWorker" in navigator) {
      await new Promise<void>((resolve) => {
        let done = false;
        const finish = () => {
          if (done) return;
          done = true;
          window.clearTimeout(timer);
          navigator.serviceWorker.removeEventListener("controllerchange", finish);
          resolve();
        };
        const timer = window.setTimeout(finish, 600);
        navigator.serviceWorker.addEventListener("controllerchange", finish, { once: true });
        try {
          waiting.postMessage({ type: "SKIP_WAITING" });
        } catch {
          finish();
        }
      });
    }
    if (typeof window !== "undefined") {
      window.location.reload();
    }
  },

  clearAppCaches: async () => {
    set({ clearingCache: true });
    try {
      if (typeof caches !== "undefined") {
        const keys = await caches.keys();
        await Promise.all(keys.map((k) => caches.delete(k)));
        return true;
      }
      const controller =
        typeof navigator !== "undefined" ? navigator.serviceWorker?.controller : null;
      if (controller) {
        await new Promise<void>((resolve) => {
          const ch = new MessageChannel();
          const timer = window.setTimeout(() => resolve(), 1500);
          ch.port1.onmessage = () => {
            window.clearTimeout(timer);
            resolve();
          };
          controller.postMessage({ type: "CLEAR_CACHES" }, [ch.port2]);
        });
        return true;
      }
      return false;
    } catch {
      return false;
    } finally {
      set({ clearingCache: false });
    }
  },
}));

/**
 * Registers global PWA listeners (`beforeinstallprompt`, `appinstalled`, display-mode,
 * online/offline, and Service Worker lifecycle) once at application startup before React mounts
 * so early install prompt events are never missed.
 */
export function initPwaLifecycle(): void {
  if (lifecycleInitialized || typeof window === "undefined") return;
  lifecycleInitialized = true;

  const updateStandalone = () => {
    const standalone = detectStandaloneMode(window);
    usePwaStore.setState((prev) => ({
      isStandalone: standalone,
      installed: prev.installed || standalone,
      canPromptInstall: standalone ? false : prev.canPromptInstall,
    }));
  };

  window.addEventListener("beforeinstallprompt", (rawEvent) => {
    rawEvent.preventDefault();
    deferredInstallEvent = rawEvent as BeforeInstallPromptEvent;
    usePwaStore.setState({
      canPromptInstall: !detectStandaloneMode(window),
    });
  });

  window.addEventListener("appinstalled", () => {
    deferredInstallEvent = null;
    usePwaStore.setState({
      canPromptInstall: false,
      installed: true,
    });
  });

  window.addEventListener("online", () => {
    usePwaStore.setState({ isOnline: true });
  });

  window.addEventListener("offline", () => {
    usePwaStore.setState({ isOnline: false });
  });

  if (typeof window.matchMedia === "function") {
    try {
      const mql = window.matchMedia("(display-mode: standalone)");
      if (typeof mql.addEventListener === "function") {
        mql.addEventListener("change", updateStandalone);
      }
    } catch {
      // ignore older Safari without MediaQueryList.addEventListener
    }
  }

  if (!("serviceWorker" in navigator)) {
    usePwaStore.setState({ swState: "unsupported" });
    return;
  }

  if (!isSecurePwaContext(window)) {
    usePwaStore.setState({ swState: "insecure" });
    return;
  }

  const hadControllerAtBoot = Boolean(navigator.serviceWorker.controller);

  navigator.serviceWorker.addEventListener("controllerchange", () => {
    if (hadControllerAtBoot) {
      usePwaStore.setState({
        swState: "active",
        updateAvailable: true,
        updateDismissed: false,
      });
    }
  });

  const registerSW = () => {
    usePwaStore.setState({ swState: "registering", swError: "" });
    navigator.serviceWorker
      .register(withBasePath("/sw.js"), { scope: withBasePath("/"), updateViaCache: "none" })
      .then((reg) => {
        swRegistration = reg;
        const bindInstalling = (worker: ServiceWorker | null) => {
          if (!worker) return;
          worker.addEventListener("statechange", () => {
            if (worker.state === "installed") {
              if (navigator.serviceWorker.controller) {
                usePwaStore.setState({
                  swState: reg.waiting ? "waiting" : "active",
                  updateAvailable: true,
                  updateDismissed: false,
                });
              } else {
                usePwaStore.setState({ swState: "active" });
              }
            } else if (worker.state === "activated") {
              usePwaStore.setState({ swState: "active" });
            }
          });
        };

        if (reg.waiting) {
          usePwaStore.setState({
            swState: "waiting",
            updateAvailable: true,
            updateDismissed: false,
          });
        } else if (reg.active) {
          usePwaStore.setState({ swState: "active" });
        }

        if (reg.installing) {
          bindInstalling(reg.installing);
        }

        reg.addEventListener("updatefound", () => {
          bindInstalling(reg.installing);
        });
      })
      .catch((err: unknown) => {
        usePwaStore.setState({
          swState: "error",
          swError: err instanceof Error ? err.message : String(err),
        });
      });
  };

  if (document.readyState === "complete") {
    registerSW();
  } else {
    window.addEventListener("load", registerSW, { once: true });
  }
}
