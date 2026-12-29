export type OverlayLayoutInput = {
  isMobile: boolean;
  containerWidth: number;
  leftWidth: number;
  statusWidth: number;
  quotaWidth: number;
  leftWrapped?: boolean;
  statusWrapped?: boolean;
  quotaWrapped?: boolean;
  gap?: number;
};

// A single row of overlay pills is 20–24px tall; two wrapped rows with a 4px
// row-gap are at least 44px tall.
export const OVERLAY_WRAPPED_HEIGHT_THRESHOLD = 30;

/**
 * Decides whether the ActionBar overlay should place the quota group (order 1)
 * before the session status group (order 2) on mobile under `wrap-reverse`.
 *
 * - Single-line fit (e.g. reply in progress with only the context pill, or
 *   Claude with only the memory pill): returns `false` so visual left-to-right
 *   order stays `[left] ... [status] [quota]`.
 * - Multi-line wrap where `left` can share the bottom row with `quota`, or
 *   where `status + quota` themselves wrap across lines: returns `true` so
 *   `wrap-reverse` keeps `[left] ... [quota]` on the bottom row (without
 *   leaving empty space on the right) and places `[status]` on the upper row.
 */
export function resolveOverlayQuotaFirst({
  isMobile,
  containerWidth,
  leftWidth,
  statusWidth,
  quotaWidth,
  leftWrapped = false,
  statusWrapped = false,
  quotaWrapped = false,
  gap = 6,
}: OverlayLayoutInput): boolean {
  if (!isMobile || containerWidth <= 0 || statusWidth <= 0 || quotaWidth <= 0) {
    return false;
  }
  const hasLeft = leftWidth > 0;
  const totalWidth =
    (hasLeft ? leftWidth + gap : 0) + statusWidth + gap + quotaWidth;
  const fitsAllOnOneLine =
    !leftWrapped && !statusWrapped && !quotaWrapped && totalWidth <= containerWidth;
  if (fitsAllOnOneLine) {
    return false;
  }
  const leftSharesBottomWithQuota =
    hasLeft &&
    !leftWrapped &&
    !quotaWrapped &&
    leftWidth + gap + quotaWidth <= containerWidth;
  const statusAndQuotaWrap =
    statusWrapped ||
    quotaWrapped ||
    statusWidth + gap + quotaWidth > containerWidth;
  return leftSharesBottomWithQuota || statusAndQuotaWrap;
}
