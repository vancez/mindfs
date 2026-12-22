import {
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  type DependencyList,
  type RefObject,
} from "react";

export type ViewportMenuPosition = {
  top: number;
  left: number;
};

type UseViewportMenuPositionOptions = {
  open: boolean;
  enabled: boolean;
  anchorRef: RefObject<HTMLElement | null>;
  menuRef: RefObject<HTMLElement | null>;
  placement?: "top" | "bottom";
  gap?: number;
  margin?: number;
  deps?: DependencyList;
};

const SETTLE_DELAYS_MS = [120, 320, 500];

export function computeViewportMenuPosition(
  anchor: DOMRect,
  menu: DOMRect,
  options: {
    placement?: "top" | "bottom";
    gap?: number;
    margin?: number;
    viewport?: {
      offsetLeft: number;
      offsetTop: number;
      width: number;
      height: number;
    };
  } = {},
): ViewportMenuPosition {
  const {
    placement = "top",
    gap = 8,
    margin = 8,
    viewport: explicitViewport,
  } = options;
  const visualViewport =
    typeof window !== "undefined" ? window.visualViewport : null;
  const viewportLeft = explicitViewport?.offsetLeft ?? visualViewport?.offsetLeft ?? 0;
  const viewportTop = explicitViewport?.offsetTop ?? visualViewport?.offsetTop ?? 0;
  const viewportWidth =
    explicitViewport?.width ??
    visualViewport?.width ??
    (typeof window !== "undefined" ? window.innerWidth : 0);
  const viewportHeight =
    explicitViewport?.height ??
    visualViewport?.height ??
    (typeof window !== "undefined" ? window.innerHeight : 0);

  const maxLeft = viewportLeft + viewportWidth - menu.width - margin;
  const left = Math.max(
    viewportLeft + margin,
    Math.min(anchor.right - menu.width, maxLeft),
  );

  const below = anchor.bottom + gap;
  const above = anchor.top - menu.height - gap;
  const rawTop =
    placement === "bottom" &&
    below + menu.height <= viewportTop + viewportHeight - margin
      ? below
      : above;
  const maxTop = Math.max(
    viewportTop + margin,
    viewportTop + viewportHeight - menu.height - margin,
  );
  const top = Math.max(viewportTop + margin, Math.min(rawTop, maxTop));

  return { top, left };
}

export function useViewportMenuPosition({
  open,
  enabled,
  anchorRef,
  menuRef,
  placement = "top",
  gap = 8,
  margin = 8,
  deps = [],
}: UseViewportMenuPositionOptions): ViewportMenuPosition | null {
  const [position, setPosition] = useState<ViewportMenuPosition | null>(null);
  const frameRef = useRef<number | null>(null);
  const timersRef = useRef<number[]>([]);

  const updatePosition = useCallback(() => {
    const anchorEl = anchorRef.current;
    const menuEl = menuRef.current;
    if (!anchorEl || !menuEl) {
      return;
    }
    const next = computeViewportMenuPosition(
      anchorEl.getBoundingClientRect(),
      menuEl.getBoundingClientRect(),
      { placement, gap, margin },
    );
    setPosition((current) =>
      current &&
      Math.abs(current.top - next.top) < 0.5 &&
      Math.abs(current.left - next.left) < 0.5
        ? current
        : next,
    );
  }, [anchorRef, menuRef, placement, gap, margin]);

  useLayoutEffect(() => {
    if (!open || !enabled) {
      setPosition(null);
      return;
    }

    const clearScheduled = () => {
      if (frameRef.current !== null) {
        window.cancelAnimationFrame(frameRef.current);
        frameRef.current = null;
      }
      for (const timer of timersRef.current) {
        window.clearTimeout(timer);
      }
      timersRef.current = [];
    };

    const queueNextFrameUpdate = () => {
      if (frameRef.current !== null) {
        window.cancelAnimationFrame(frameRef.current);
      }
      frameRef.current = window.requestAnimationFrame(() => {
        frameRef.current = null;
        updatePosition();
      });
    };

    const scheduleSettleUpdates = () => {
      updatePosition();
      queueNextFrameUpdate();
      for (const timer of timersRef.current) {
        window.clearTimeout(timer);
      }
      timersRef.current = SETTLE_DELAYS_MS.map((delay) =>
        window.setTimeout(updatePosition, delay),
      );
    };

    const handleViewportChange = () => {
      updatePosition();
      queueNextFrameUpdate();
    };

    const handleScroll = (event: Event) => {
      const target = event.target;
      if (target instanceof Node && menuRef.current?.contains(target)) {
        return;
      }
      handleViewportChange();
    };

    // Measure immediately before paint and re-check as any in-flight mobile
    // keyboard transition finishes settling.
    scheduleSettleUpdates();

    const visualViewport = window.visualViewport;
    visualViewport?.addEventListener("resize", handleViewportChange);
    visualViewport?.addEventListener("scroll", handleViewportChange);
    window.addEventListener("resize", handleViewportChange);
    window.addEventListener("orientationchange", scheduleSettleUpdates);
    window.addEventListener("scroll", handleScroll, true);
    window.addEventListener("focusin", scheduleSettleUpdates);
    window.addEventListener("focusout", scheduleSettleUpdates);
    window.addEventListener(
      "mindfs:safe-area-updated",
      handleViewportChange as EventListener,
    );

    let resizeObserver: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      resizeObserver = new ResizeObserver(handleViewportChange);
      const observed = new Set<Element>();
      const observeIfPresent = (el: Element | null | undefined) => {
        if (el && !observed.has(el)) {
          observed.add(el);
          resizeObserver?.observe(el);
        }
      };
      observeIfPresent(anchorRef.current);
      observeIfPresent(menuRef.current);
      observeIfPresent(document.getElementById("root"));
      observeIfPresent(anchorRef.current?.closest('[data-onboarding="action-bar"]'));
    }

    let mutationObserver: MutationObserver | null = null;
    if (typeof MutationObserver !== "undefined") {
      mutationObserver = new MutationObserver(handleViewportChange);
      mutationObserver.observe(document.documentElement, {
        attributes: true,
        attributeFilter: ["style"],
      });
    }

    return () => {
      clearScheduled();
      visualViewport?.removeEventListener("resize", handleViewportChange);
      visualViewport?.removeEventListener("scroll", handleViewportChange);
      window.removeEventListener("resize", handleViewportChange);
      window.removeEventListener("orientationchange", scheduleSettleUpdates);
      window.removeEventListener("scroll", handleScroll, true);
      window.removeEventListener("focusin", scheduleSettleUpdates);
      window.removeEventListener("focusout", scheduleSettleUpdates);
      window.removeEventListener(
        "mindfs:safe-area-updated",
        handleViewportChange as EventListener,
      );
      resizeObserver?.disconnect();
      mutationObserver?.disconnect();
    };
  }, [open, enabled, anchorRef, menuRef, updatePosition]);

  useLayoutEffect(() => {
    if (!open || !enabled) {
      return;
    }
    updatePosition();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, enabled, updatePosition, ...deps]);

  return open && enabled ? position : null;
}
