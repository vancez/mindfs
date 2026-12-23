// Above these limits a full-file Prism pass costs seconds and hundreds of MB
// of heap; virtualized files larger than this fall back to escaped plain text
// windows while still using the same line slicing as highlighted windows.
export const WHOLE_FILE_HIGHLIGHT_MAX_LINES = 4000;
export const WHOLE_FILE_HIGHLIGHT_MAX_CHARS = 512 * 1024;

export function canHighlightCodeWholeFile(
  content: string,
  lineCount: number,
): boolean {
  return (
    lineCount <= WHOLE_FILE_HIGHLIGHT_MAX_LINES &&
    content.length <= WHOLE_FILE_HIGHLIGHT_MAX_CHARS
  );
}

export function canHighlightCodeWindow(windowText: string): boolean {
  return windowText.length <= WHOLE_FILE_HIGHLIGHT_MAX_CHARS;
}

export function escapeCodeHtml(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

export function sliceEscapedCodeWindow(
  lines: readonly string[],
  startLine: number,
  endLine: number,
): string {
  const from = Math.max(1, startLine);
  const to = Math.min(lines.length, endLine);
  if (to < from) return "";
  return escapeCodeHtml(lines.slice(from - 1, to).join("\n"));
}

// Split Prism's highlighted HTML into per-line HTML fragments while closing
// and reopening token spans across line breaks, so a virtualized viewer can
// render any contiguous window of lines from the same whole-file tokenization.
export function splitHighlightedHtmlLines(html: string): string[] {
  const lines: string[] = [];
  const openTags: string[] = [];
  let current = "";
  let i = 0;
  while (i < html.length) {
    if (html[i] === "<") {
      const end = html.indexOf(">", i);
      if (end < 0) {
        current += html.slice(i);
        break;
      }
      const tag = html.slice(i, end + 1);
      if (tag.startsWith("</")) {
        openTags.pop();
        current += tag;
      } else {
        if (!tag.endsWith("/>")) {
          openTags.push(tag);
        }
        current += tag;
      }
      i = end + 1;
      continue;
    }
    let next = html.indexOf("<", i);
    if (next < 0) next = html.length;
    const text = html.slice(i, next);
    let start = 0;
    for (
      let newline = text.indexOf("\n");
      newline >= 0;
      newline = text.indexOf("\n", start)
    ) {
      current += text.slice(start, newline);
      lines.push(current + openTags.map(() => "</span>").join(""));
      current = openTags.join("");
      start = newline + 1;
    }
    current += text.slice(start);
    i = next;
  }
  lines.push(current);
  return lines;
}
