export type FocusRegion = "left" | "right" | "main";

export const FOCUS_REGION_ATTR = "data-mindfs-focus-region";

let lastFocusRegion: FocusRegion | null = null;
let trackingInstallCount = 0;

export function getLastFocusRegion(): FocusRegion | null {
  return lastFocusRegion;
}

export function setLastFocusRegion(region: FocusRegion | null) {
  lastFocusRegion = region;
}

export function isFocusRegionTrackingInstalled(): boolean {
  return trackingInstallCount > 0;
}

export function focusRegionFromTarget(target: EventTarget | null): FocusRegion | null {
  if (typeof Element === "undefined" || !(target instanceof Element)) {
    return null;
  }
  const node = target.closest(`[${FOCUS_REGION_ATTR}]`);
  const value = node?.getAttribute(FOCUS_REGION_ATTR);
  return value === "left" || value === "right" || value === "main"
    ? value
    : null;
}

// Records which shell region (left sidebar, right sidebar, or middle content)
// was last clicked or focused. Ctrl/Cmd+F routing uses it to pick the search
// belonging to that region; clicks outside any region (menus, dialogs) keep
// the previous value.
export function installFocusRegionTracking(): () => void {
  if (typeof window === "undefined") {
    return () => {};
  }
  const record = (event: Event) => {
    const region = focusRegionFromTarget(event.target);
    if (region) {
      lastFocusRegion = region;
    }
  };
  trackingInstallCount += 1;
  window.addEventListener("pointerdown", record, true);
  window.addEventListener("focusin", record, true);
  return () => {
    trackingInstallCount = Math.max(0, trackingInstallCount - 1);
    if (trackingInstallCount === 0) {
      lastFocusRegion = null;
    }
    window.removeEventListener("pointerdown", record, true);
    window.removeEventListener("focusin", record, true);
  };
}
