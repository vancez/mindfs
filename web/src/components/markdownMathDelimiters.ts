export function normalizeMarkdownMathDelimiters(content: string): string {
  const lines = content.split("\n");
  let fenced = false;
  let fenceMarker = "";

  return lines
    .map((line) => {
      const fenceMatch = /^(\s*)(`{3,}|~{3,})/.exec(line);
      if (fenceMatch) {
        const marker = fenceMatch[2][0];
        if (!fenced) {
          fenced = true;
          fenceMarker = marker;
        } else if (marker === fenceMarker) {
          fenced = false;
          fenceMarker = "";
        }
        return line;
      }

      if (fenced) return line;

      const trimmed = line.trim();
      if (trimmed === "\\[" || trimmed === "\\]") {
        return `${line.slice(0, line.indexOf(trimmed))}$`;
      }

      return line.replace(/\\\((.+?)\\\)/g, (_match, formula: string) => `$${formula}$`);
    })
    .join("\n");
}
