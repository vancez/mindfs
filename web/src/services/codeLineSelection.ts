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

export function extractLineRangesFromLines(
  allLines: readonly string[],
  ranges: readonly CodeLineRange[],
): string {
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

export function extractLineRangesText(
  content: string,
  ranges: readonly CodeLineRange[],
): string {
  return extractLineRangesFromLines(content.split("\n"), ranges);
}

export function applySparseLineRangeOperation(
  baseRanges: readonly CodeLineRange[],
  anchorLine: number,
  targetLine: number,
  mode: "add" | "remove",
  availableLines: readonly number[],
): CodeLineRange[] {
  if (mode === "remove") {
    return applyLineRangeOperation(baseRanges, anchorLine, targetLine, "remove");
  }
  const opRange = normalizeLineRange({ startLine: anchorLine, endLine: targetLine });
  const base = mergeLineRanges(baseRanges);
  if (!opRange || availableLines.length === 0) return base;

  const addedRanges: CodeLineRange[] = [];
  let runStart: number | null = null;
  let runEnd: number | null = null;
  for (const line of availableLines) {
    if (line < opRange.startLine) continue;
    if (line > opRange.endLine) break;
    if (runStart === null || runEnd === null) {
      runStart = line;
      runEnd = line;
    } else if (line <= runEnd + 1) {
      if (line > runEnd) runEnd = line;
    } else {
      addedRanges.push({ startLine: runStart, endLine: runEnd });
      runStart = line;
      runEnd = line;
    }
  }
  if (runStart !== null && runEnd !== null) {
    addedRanges.push({ startLine: runStart, endLine: runEnd });
  }
  if (addedRanges.length === 0) return base;
  return mergeLineRanges([...base, ...addedRanges]);
}

export function extractLineRangesFromMap(
  lineTextByNumber: ReadonlyMap<number, string>,
  ranges: readonly CodeLineRange[],
): string {
  const merged = mergeLineRanges(ranges);
  if (merged.length === 0) return "";
  const sections: Array<{ range: CodeLineRange; lines: string[] }> = [];
  for (const range of merged) {
    let currentStart: number | null = null;
    let currentEnd: number | null = null;
    let currentLines: string[] = [];
    const flush = () => {
      if (currentStart !== null && currentEnd !== null) {
        sections.push({
          range: { startLine: currentStart, endLine: currentEnd },
          lines: currentLines,
        });
      }
      currentStart = null;
      currentEnd = null;
      currentLines = [];
    };
    for (let line = range.startLine; line <= range.endLine; line += 1) {
      if (lineTextByNumber.has(line)) {
        if (currentStart === null) currentStart = line;
        currentEnd = line;
        currentLines.push(lineTextByNumber.get(line) ?? "");
      } else {
        flush();
      }
    }
    flush();
  }
  if (sections.length === 0) return "";
  if (sections.length === 1) {
    return sections[0].lines.join("\n");
  }
  return sections
    .map((section) => `[${formatLineRange(section.range)}]\n${section.lines.join("\n")}`)
    .join("\n\n");
}

export function lineNumberFromGutterClientY(
  clientY: number,
  gutterTop: number,
  paddingTop: number,
  lineHeight: number,
  lineCount: number,
): number {
  if (lineCount <= 0) return 1;
  const raw = Math.floor((clientY - gutterTop - paddingTop) / lineHeight) + 1;
  return Math.max(1, Math.min(lineCount, raw));
}

export function computeCodeVisibleWindow(params: {
  scrollTop: number;
  viewportHeight: number;
  paddingTop: number;
  lineHeight: number;
  lineCount: number;
  overscanLines?: number;
  chunkLines?: number;
}): { startLine: number; endLine: number } {
  const {
    scrollTop,
    viewportHeight,
    paddingTop,
    lineHeight,
    lineCount,
    overscanLines = 80,
    chunkLines = 40,
  } = params;
  if (lineCount <= 0) {
    return { startLine: 1, endLine: 0 };
  }
  const visibleTop = Math.max(0, scrollTop - paddingTop);
  const firstVisible = Math.floor(visibleTop / lineHeight) + 1;
  const visibleCount = Math.max(1, Math.ceil((viewportHeight || 800) / lineHeight));
  const lastVisible = firstVisible + visibleCount;
  const rawStart = Math.max(1, firstVisible - overscanLines);
  const quantizedStart =
    Math.floor((rawStart - 1) / chunkLines) * chunkLines + 1;
  const rawEnd = Math.min(lineCount, lastVisible + overscanLines);
  const quantizedEnd = Math.min(
    lineCount,
    Math.ceil(rawEnd / chunkLines) * chunkLines,
  );
  return {
    startLine: Math.max(1, Math.min(lineCount, quantizedStart)),
    endLine: Math.max(1, Math.min(lineCount, quantizedEnd)),
  };
}
