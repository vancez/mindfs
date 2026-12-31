export const BLOCK_DURATION_MIN_MS = 1000;

export function formatSessionDuration(startISO: string | undefined, endISO: string | undefined): string {
  const start = Date.parse(startISO || "");
  const end = Date.parse(endISO || "");
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) {
    return "";
  }

  const seconds = Math.floor((end - start) / 1000);
  if (seconds <= 0) {
    return "";
  }
  if (seconds <= 100) {
    return `(${seconds}s)`;
  }
  return `(${Math.floor(seconds / 60)}m)`;
}

export function formatBlockDurationMs(
  durationMs: number | undefined,
  options?: { live?: boolean },
): string {
  const ms = Number(durationMs);
  if (!Number.isFinite(ms) || ms <= BLOCK_DURATION_MIN_MS) {
    return "";
  }
  if (options?.live) {
    const totalSeconds = Math.floor(ms / 1000);
    if (totalSeconds < 1) {
      return "";
    }
    if (totalSeconds < 60) {
      return `${totalSeconds}s`;
    }
    const mins = Math.floor(totalSeconds / 60);
    const secs = totalSeconds % 60;
    return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
  }
  if (ms < 60_000) {
    return `${(ms / 1000).toFixed(1)}s`;
  }
  let mins = Math.floor(ms / 60_000);
  let secs = Math.round((ms % 60_000) / 1000);
  if (secs === 60) {
    mins += 1;
    secs = 0;
  }
  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}
