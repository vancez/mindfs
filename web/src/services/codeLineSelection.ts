export type CodeLineRange = {
  startLine: number;
  endLine: number;
};

export function normalizeLineRange(
  range: CodeLineRange,
  maxLine?: number,
): CodeLineRange | null {
  let startLine = Math.min(range.startLine, range.endLine);
  let endLine = Math.max(range.startLine, range.endLine);
  if (!Number.isFinite(startLine) || !Number.isFinite(endLine)) return null;
  startLine = Math.max(1, Math.trunc(startLine));
  endLine = Math.max(1, Math.trunc(endLine));
  if (typeof maxLine === "number") {
    if (maxLine < 1) return null;
    if (startLine > maxLine) return null;
    endLine = Math.min(maxLine, endLine);
  }
  if (endLine < startLine) return null;
  return { startLine, endLine };
}

export function mergeLineRanges(
  ranges: readonly CodeLineRange[],
  maxLine?: number,
): CodeLineRange[] {
  const normalized: CodeLineRange[] = [];
  for (const range of ranges) {
    const clean = normalizeLineRange(range, maxLine);
    if (clean) normalized.push(clean);
  }
  if (normalized.length <= 1) return normalized;
  normalized.sort((a, b) =>
    a.startLine !== b.startLine ? a.startLine - b.startLine : a.endLine - b.endLine,
  );
  const merged: CodeLineRange[] = [{ ...normalized[0] }];
  for (let i = 1; i < normalized.length; i += 1) {
    const prev = merged[merged.length - 1];
    const curr = normalized[i];
    if (curr.startLine <= prev.endLine + 1) {
      if (curr.endLine > prev.endLine) {
        prev.endLine = curr.endLine;
      }
    } else {
      merged.push({ ...curr });
    }
  }
  return merged;
}

export function isLineSelected(
  ranges: readonly CodeLineRange[],
  line: number,
): boolean {
  for (const range of ranges) {
    if (line >= range.startLine && line <= range.endLine) {
      return true;
    }
  }
  return false;
}

export function applyLineRangeOperation(
  baseRanges: readonly CodeLineRange[],
  anchorLine: number,
  targetLine: number,
  mode: "add" | "remove",
  maxLine?: number,
): CodeLineRange[] {
  const opRange = normalizeLineRange(
    { startLine: anchorLine, endLine: targetLine },
    maxLine,
  );
  const base = mergeLineRanges(baseRanges, maxLine);
  if (!opRange) return base;

  if (mode === "add") {
    return mergeLineRanges([...base, opRange], maxLine);
  }

  // mode === "remove": subtract opRange from each existing range
  const next: CodeLineRange[] = [];
  for (const range of base) {
    if (range.endLine < opRange.startLine || range.startLine > opRange.endLine) {
      next.push(range);
      continue;
    }
    if (range.startLine < opRange.startLine) {
      next.push({ startLine: range.startLine, endLine: opRange.startLine - 1 });
    }
    if (range.endLine > opRange.endLine) {
      next.push({ startLine: opRange.endLine + 1, endLine: range.endLine });
    }
  }
  return next;
}

export function formatLineRange(range: CodeLineRange): string {
  return range.startLine === range.endLine
    ? `L${range.startLine}`
    : `L${range.startLine}-${range.endLine}`;
}

export function formatLineRanges(ranges: readonly CodeLineRange[]): string {
  return mergeLineRanges(ranges).map(formatLineRange).join(", ");
}

export function extractLineRangesText(
  content: string,
  ranges: readonly CodeLineRange[],
): string {
  const allLines = content.split("\n");
  const merged = mergeLineRanges(ranges, allLines.length);
  if (merged.length === 0) return "";
  if (merged.length === 1) {
    return allLines.slice(merged[0].startLine - 1, merged[0].endLine).join("\n");
  }
  return merged
    .map((range) => {
      const body = allLines.slice(range.startLine - 1, range.endLine).join("\n");
      return `[${formatLineRange(range)}]\n${body}`;
    })
    .join("\n\n");
}
