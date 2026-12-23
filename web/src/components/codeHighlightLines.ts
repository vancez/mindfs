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
