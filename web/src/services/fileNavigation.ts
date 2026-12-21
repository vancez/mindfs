const WINDOWS_DRIVE_RE = /^[A-Za-z]:(?:\/|$)/;
const LEADING_SLASH_WINDOWS_DRIVE_RE = /^\/([A-Za-z]:(?:\/|$))/;

export function isAbsoluteFilePath(value: string): boolean {
  const normalized = String(value || "").replace(/\\/g, "/");
  return normalized.startsWith("/") || WINDOWS_DRIVE_RE.test(normalized);
}

export function normalizePathForRoot(value: string, rootPath?: string): string {
  let path = String(value || "").replace(/\\/g, "/").replace(/\/+$/g, "");
  if (LEADING_SLASH_WINDOWS_DRIVE_RE.test(path)) {
    path = path.slice(1);
  }
  const root = String(rootPath || "").replace(/\\/g, "/").replace(/\/+$/g, "");
  if (!root) return path;
  if (WINDOWS_DRIVE_RE.test(path) && WINDOWS_DRIVE_RE.test(root)) {
    const pathLower = path.toLowerCase();
    const rootLower = root.toLowerCase();
    if (pathLower === rootLower) return "";
    if (pathLower.startsWith(`${rootLower}/`)) return path.slice(root.length + 1);
    return path;
  }
  if (path === root) return "";
  if (path.startsWith(`${root}/`)) return path.slice(root.length + 1);
  return path;
}

export function parseFileLocation(path: string): {
  path: string;
  targetLine?: number;
  targetColumn?: number;
} {
  const raw = String(path || "");
  const [base, fragment = ""] = raw.split("#", 2);
  if (fragment) {
    const match = /^L(\d+)(?:C(\d+))?(?:-L?\d+(?:C\d+)?)?$/i.exec(fragment.trim());
    if (match) {
      const targetLine = Number.parseInt(match[1], 10);
      const targetColumn = match[2] ? Number.parseInt(match[2], 10) : undefined;
      return {
        path: base,
        targetLine:
          Number.isFinite(targetLine) && targetLine > 0 ? targetLine : undefined,
        targetColumn:
          targetColumn && Number.isFinite(targetColumn) && targetColumn > 0
            ? targetColumn
            : undefined,
      };
    }
  }

  const colonMatch = /^(.*?):(\d+)(?::(\d+))?(?:-\d+(?::\d+)?)?$/.exec(base.trim());
  if (!colonMatch || !colonMatch[1] || /^[A-Za-z]$/.test(colonMatch[1])) {
    return { path: base };
  }
  const targetLine = Number.parseInt(colonMatch[2], 10);
  const targetColumn = colonMatch[3]
    ? Number.parseInt(colonMatch[3], 10)
    : undefined;
  return {
    path: colonMatch[1],
    targetLine:
      Number.isFinite(targetLine) && targetLine > 0 ? targetLine : undefined,
    targetColumn:
      targetColumn && Number.isFinite(targetColumn) && targetColumn > 0
        ? targetColumn
        : undefined,
  };
}

export async function shouldRedirectToRelayNodes(
  status: number,
  errorCode: string,
  probeNodeStatus: () => Promise<number>,
): Promise<boolean> {
  // Connector outages are recoverable. Keep the page and its reconnect loop.
  if (["node_offline", "connector_unavailable"].includes(errorCode)) return false;
  if (["forbidden", "node_not_found"].includes(errorCode)) {
    return true;
  }
  if (![403, 404].includes(status)) return false;
  // A file or directory error does not establish that the node is unavailable.
  try {
    return [403, 404].includes(await probeNodeStatus());
  } catch {
    return false;
  }
}

export function scrollElementIntoCenter(
  target: HTMLElement,
  container?: HTMLElement | null,
): boolean {
  if (container) {
    const containerRect = container.getBoundingClientRect();
    const targetRect = target.getBoundingClientRect();
    if (containerRect.height <= 0 || targetRect.height <= 0) {
      return false;
    }
    const nextScrollTop =
      container.scrollTop +
      (targetRect.top - containerRect.top) -
      (containerRect.height - targetRect.height) / 2;
    container.scrollTop = Math.max(0, nextScrollTop);
    return true;
  }
  target.scrollIntoView({ block: "center", behavior: "auto" });
  return true;
}
