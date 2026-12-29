// Must stay in sync with the max-width media query that applies the mobile
// fixed layout for #root in index.css.
export const MOBILE_LAYOUT_QUERY = "(max-width: 767px)";

/**
 * Returns the visual-viewport offset that #root may use as its top inset.
 *
 * #root only consumes the offset in the mobile fixed layout, and native shells
 * already pin it at 0. Writing a non-zero offset from any other layout lets a
 * value measured in landscape survive the return to portrait and shift the
 * whole page down.
 */
export function computeViewportOffsetTop(
  isNativeShell: boolean,
  mobileLayout: boolean,
  visualViewportOffsetTop: number | null | undefined,
): number {
  if (isNativeShell || !mobileLayout) {
    return 0;
  }
  const offsetTop = Number(visualViewportOffsetTop);
  if (!Number.isFinite(offsetTop) || offsetTop <= 0) {
    return 0;
  }
  return offsetTop;
}

/**
 * Computes the web/PWA viewport height from window.innerHeight and
 * visualViewport.height. Clamps visualViewport.height against innerHeight so
 * an oversized iOS standalone reading or mid-rotation value cannot push the
 * bottom composer off-screen.
 */
export function computeWebViewportHeight(
  innerHeight: number | null | undefined,
  visualViewportHeight: number | null | undefined,
): number {
  const layout = Number(innerHeight);
  const visual = Number(visualViewportHeight);
  const validLayout = Number.isFinite(layout) && layout > 0 ? layout : 0;
  const validVisual = Number.isFinite(visual) && visual > 0 ? visual : 0;
  if (validLayout > 0 && validVisual > 0) {
    return Math.min(validLayout, validVisual);
  }
  return validVisual || validLayout;
}

type ResumeSyncDocument = Pick<
  Document,
  "visibilityState" | "addEventListener" | "removeEventListener"
>;

type ResumeSyncWindow = Pick<Window, "addEventListener" | "removeEventListener">;

/**
 * Re-syncs viewport metrics when iOS WebKit/PWA returns from the background.
 * Avoids calling blur() on visibilitychange/pagehide: blurring while iOS is
 * suspending the PWA can leave the next keyboard focus bouncing or detached
 * from visualViewport resizing.
 */
export function installIOSResumeViewportSync(options: {
  isIOS: boolean;
  doc?: ResumeSyncDocument | null;
  win?: ResumeSyncWindow | null;
  onResume: () => void;
}): () => void {
  const {
    isIOS,
    doc = typeof document !== "undefined" ? document : null,
    win = typeof window !== "undefined" ? window : null,
    onResume,
  } = options;
  if (!isIOS || !doc || !win) {
    return () => {};
  }

  const onVisibilityChange = () => {
    if (doc.visibilityState === "visible") {
      onResume();
    }
  };
  const onPageShow = () => {
    onResume();
  };

  doc.addEventListener("visibilitychange", onVisibilityChange);
  win.addEventListener("pageshow", onPageShow);

  return () => {
    doc.removeEventListener("visibilitychange", onVisibilityChange);
    win.removeEventListener("pageshow", onPageShow);
  };
}
