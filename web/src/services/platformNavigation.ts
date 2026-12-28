import { getNativeBridge } from "./nativeBridge";
import { isNativeShellRuntime } from "./runtime";

type ExternalBrowserBridge = {
  open?: (url: string) => string | void;
};

export function openExternalURL(url: string): void {
  if (typeof window === "undefined") {
    return;
  }
  if (isNativeShellRuntime()) {
    const native = getNativeBridge();
    if (typeof native?.openExternalURL === "function") {
      const result = native.openExternalURL(url);
      if (result instanceof Promise) {
        void result.catch((error) => {
          console.warn("[platform-navigation] native external browser failed", error);
          window.open(url, "_blank", "noopener,noreferrer");
        });
        return;
      }
      if (!result) {
        return;
      }
      console.warn("[platform-navigation] native external browser failed", result);
    }
    const bridge = (window as Window & {
      MindFSExternalBrowser?: ExternalBrowserBridge;
    }).MindFSExternalBrowser;
    if (typeof bridge?.open === "function") {
      const error = bridge.open(url);
      if (!error) {
        return;
      }
      console.warn("[platform-navigation] native external browser failed", error);
    }
    window.open(url, "_blank", "noopener,noreferrer");
    return;
  }
  window.open(url, "_blank", "noopener,noreferrer");
}

export function openCustomSchemeURL(url: string): boolean {
  if (typeof window === "undefined") {
    return false;
  }
  const trimmed = String(url || "").trim();
  if (
    !trimmed ||
    !/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmed) ||
    /^(javascript|vbscript|data|blob|about):/i.test(trimmed)
  ) {
    return false;
  }
  if (isNativeShellRuntime() || /^https?:/i.test(trimmed)) {
    openExternalURL(trimmed);
    return true;
  }
  if (typeof document === "undefined" || !document.body) {
    window.location.assign(trimmed);
    return true;
  }
  const link = document.createElement("a");
  link.href = trimmed;
  link.rel = "noopener noreferrer";
  link.style.display = "none";
  document.body.appendChild(link);
  link.click();
  link.remove();
  return true;
}

export function replaceLocation(url: string): void {
  if (typeof window === "undefined") {
    return;
  }
  window.location.replace(url);
}
