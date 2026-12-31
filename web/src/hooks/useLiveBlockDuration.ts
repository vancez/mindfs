import { useEffect, useRef, useState } from "react";
import { formatBlockDurationMs } from "../services/sessionDuration";

export function useLiveBlockDuration(options: {
  active: boolean;
  startedAt?: number;
  durationMs?: number;
  disabled?: boolean;
}): string {
  const { active, startedAt, durationMs, disabled = false } = options;
  const fallbackStartRef = useRef<number>(0);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  if (active && !disabled) {
    if (typeof startedAt === "number" && startedAt > 0) {
      fallbackStartRef.current = startedAt;
    } else if (fallbackStartRef.current <= 0) {
      fallbackStartRef.current = Date.now();
    }
  } else {
    fallbackStartRef.current = 0;
  }

  useEffect(() => {
    if (!active || disabled) {
      return;
    }
    setNowMs(Date.now());
    const id = window.setInterval(() => {
      setNowMs(Date.now());
    }, 500);
    return () => {
      window.clearInterval(id);
    };
  }, [active, disabled, startedAt]);

  if (disabled) {
    return "";
  }
  if (active) {
    const start =
      typeof startedAt === "number" && startedAt > 0
        ? startedAt
        : fallbackStartRef.current;
    const elapsed = Math.max(
      typeof durationMs === "number" && durationMs > 0 ? durationMs : 0,
      start > 0 ? nowMs - start : 0,
    );
    return formatBlockDurationMs(elapsed, { live: true });
  }
  return formatBlockDurationMs(durationMs);
}
