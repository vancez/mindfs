type MarkdownNode = {
  type: string;
  url?: string;
  value?: string;
  children?: MarkdownNode[];
};

type Opener = {
  nodeIndex: number;
  offset: number;
};

type DelimiterCut = {
  index: number;
  marker: string;
  opener: Opener;
};

// Full-width punctuation that ends a URL in CJK prose. GFM autolink literals
// only stop at whitespace, so they swallow this punctuation and everything
// after it up to the next space into the link.
const CJK_PUNCTUATION_RE = /[。、，．：；！？（）【】《》〈〉「」『』“”‘’…—～・]/u;

// Single-char emphasis markers are common inside URLs (`path_(foo)_bar`), so
// only treat them as a swallowed closing delimiter when the URL does not
// continue with an ASCII URL character after them.
const ASCII_URL_CHAR_RE = /[A-Za-z0-9/._-]/;
const LETTER_OR_NUMBER_RE = /[\p{L}\p{N}]/u;

// Same trailing punctuation GFM strips from autolinks, so punctuation that
// lands at the end of a URL after cutting behaves the same way.
const TRAILING_URL_PUNCTUATION = new Set([
  "!",
  '"',
  "'",
  ")",
  "*",
  ",",
  ".",
  ":",
  ";",
  "?",
  "_",
  "~",
]);

/**
 * GFM autolink literals end at whitespace, which misparses autolinks embedded
 * in prose:
 *
 * - Inline JSON such as `{"url":"https://example.com","prompt":"..."}` becomes
 *   one link whose href swallows `","prompt":"..."`. Raw quotes cannot appear
 *   in a real URL, so cut such links at the first quote and leave the remainder
 *   as plain text.
 * - CJK prose has no spaces around full-width punctuation:
 *   `**https://example.com/**（说明）` becomes a literal `**` plus a link whose
 *   href swallows `**（说明）`, so neither the bold nor the link is right. Cut
 *   the link at the first full-width punctuation mark, and restore an
 *   emphasis/strikethrough span whose closing delimiter was swallowed.
 */
export function remarkRepairAutolinks() {
  return (tree: MarkdownNode) => {
    repairChildLinks(tree);
  };
}

function repairChildLinks(node: MarkdownNode) {
  if (!Array.isArray(node.children)) return;
  const next: MarkdownNode[] = [];
  for (const child of node.children) {
    const repaired = repairAutolink(next, child);
    if (repaired) {
      next.push(...repaired);
      continue;
    }
    const parts = splitQuotedAutolink(child);
    if (parts) {
      next.push(...parts);
      continue;
    }
    repairChildLinks(child);
    next.push(child);
  }
  node.children = mergeAdjacentText(next);
}

function mergeAdjacentText(nodes: MarkdownNode[]): MarkdownNode[] {
  const merged: MarkdownNode[] = [];
  for (const node of nodes) {
    const last = merged[merged.length - 1];
    if (last && last.type === "text" && node.type === "text") {
      last.value = `${last.value ?? ""}${node.value ?? ""}`;
    } else {
      merged.push(node);
    }
  }
  return merged;
}

function repairAutolink(prev: MarkdownNode[], node: MarkdownNode): MarkdownNode[] | null {
  if (node.type !== "link" || typeof node.url !== "string") return null;
  // Only repair bare autolinks (link text mirrors the URL, or the
  // `http://www.…` form), never a labeled `[text](href)` link.
  const child = node.children?.length === 1 ? node.children[0] : undefined;
  if (!child || child.type !== "text" || typeof child.value !== "string") return null;
  const display = child.value;
  let prefix = "";
  if (node.url === `http://${display}`) {
    prefix = "http://";
  } else if (node.url !== display) {
    return null;
  }

  const punctuationIndex = findCjkPunctuationIndex(display);
  const delimiterCut = findClosingDelimiter(prev, display);
  let cutIndex = punctuationIndex >= 0 ? punctuationIndex : display.length;
  let delimiter: DelimiterCut | null = null;
  if (delimiterCut && delimiterCut.index < cutIndex) {
    cutIndex = delimiterCut.index;
    delimiter = delimiterCut;
  }
  if (cutIndex >= display.length) return null;

  const trimmed = trimTrailingUrlPunctuation(display.slice(0, cutIndex));
  if (!trimmed) return null;

  // Punctuation trimmed off the URL stays visible as plain text, matching
  // GFM's own trail handling; a consumed delimiter marker is not text.
  const tailText = delimiter
    ? display.slice(trimmed.length, delimiter.index) + display.slice(delimiter.index + delimiter.marker.length)
    : display.slice(trimmed.length);

  const link: MarkdownNode = {
    ...node,
    url: `${prefix}${trimmed}`,
    children: [{ ...child, value: trimmed }],
  };
  const tail: MarkdownNode[] = tailText ? [{ type: "text", value: tailText }] : [];
  if (!delimiter) return [link, ...tail];

  const openerNode = prev[delimiter.opener.nodeIndex];
  const openerValue = openerNode.value ?? "";
  const before = openerValue.slice(0, delimiter.opener.offset);
  const inside = openerValue.slice(delimiter.opener.offset + delimiter.marker.length);
  const between = prev.slice(delimiter.opener.nodeIndex + 1);
  prev.splice(delimiter.opener.nodeIndex);
  if (before) prev.push({ type: "text", value: before });
  const wrapped: MarkdownNode[] = [];
  if (inside) wrapped.push({ type: "text", value: inside });
  wrapped.push(...between, link);
  prev.push(wrapWithDelimiter(delimiter.marker, wrapped));
  return tail;
}

function findCjkPunctuationIndex(text: string): number {
  const match = CJK_PUNCTUATION_RE.exec(text);
  return match ? match.index : -1;
}

function findClosingDelimiter(prev: MarkdownNode[], text: string): DelimiterCut | null {
  for (let i = 1; i < text.length; i += 1) {
    const char = text[i];
    if (char !== "*" && char !== "_" && char !== "~") continue;
    // Only consider the start of a delimiter run; longer runs are handled as
    // a whole by `closingDelimiterMarkers`.
    if (text[i - 1] === char) continue;
    let run = 1;
    while (text[i + run] === char) run += 1;
    const markers = closingDelimiterMarkers(char, run, text[i + run] ?? "");
    for (const marker of markers) {
      const opener = findOpener(prev, marker);
      if (opener) return { index: i, marker, opener };
    }
  }
  return null;
}

function closingDelimiterMarkers(char: string, run: number, after: string): string[] {
  if (char === "~") return run >= 2 ? ["~~"] : [];
  if (run >= 3) return [`${char}${char}${char}`, `${char}${char}`];
  if (run === 2) return [`${char}${char}`];
  if (after && ASCII_URL_CHAR_RE.test(after)) return [];
  return [char];
}

function findOpener(prev: MarkdownNode[], marker: string): Opener | null {
  for (let nodeIndex = prev.length - 1; nodeIndex >= 0; nodeIndex -= 1) {
    const node = prev[nodeIndex];
    if (node.type !== "text" || typeof node.value !== "string") continue;
    let from = node.value.length;
    while (from >= 0) {
      const offset = node.value.lastIndexOf(marker, from);
      if (offset < 0) break;
      if (delimiterCanOpenAt(node.value, offset, marker)) {
        return { nodeIndex, offset };
      }
      if (offset === 0) break;
      from = offset - 1;
    }
  }
  return null;
}

function delimiterCanOpenAt(value: string, offset: number, marker: string): boolean {
  const char = marker[0];
  if (marker.length === 1) {
    // A lone `*` pairs with a lone `*`; a `**` run pairs with `**`.
    if (value[offset - 1] === char || value[offset + 1] === char) return false;
  }
  const before = offset > 0 ? value[offset - 1] : "";
  const after = offset + marker.length < value.length ? value[offset + marker.length] : "";
  if (after && /\s/u.test(after)) return false;
  // Underscore emphasis cannot open inside a word.
  if (char === "_" && LETTER_OR_NUMBER_RE.test(before)) return false;
  // `2*3` between letters/digits is arithmetic, not an unmatched opener.
  if (char === "*" && LETTER_OR_NUMBER_RE.test(before) && LETTER_OR_NUMBER_RE.test(after)) {
    return false;
  }
  return true;
}

function wrapWithDelimiter(marker: string, children: MarkdownNode[]): MarkdownNode {
  switch (marker) {
    case "**":
    case "__":
      return { type: "strong", children };
    case "*":
    case "_":
      return { type: "emphasis", children };
    case "~~":
      return { type: "delete", children };
    default:
      // `***` / `___`: emphasis around strong, matching CommonMark nesting.
      return { type: "emphasis", children: [{ type: "strong", children }] };
  }
}

function trimTrailingUrlPunctuation(url: string): string {
  let end = url.length;
  while (end > 0) {
    const char = url[end - 1];
    if (TRAILING_URL_PUNCTUATION.has(char)) {
      end -= 1;
      continue;
    }
    if (char === ")") {
      let opens = 0;
      let closes = 0;
      for (let i = 0; i < end; i += 1) {
        if (url[i] === "(") opens += 1;
        else if (url[i] === ")") closes += 1;
      }
      if (closes > opens) {
        end -= 1;
        continue;
      }
    }
    break;
  }
  return url.slice(0, end);
}

function splitQuotedAutolink(node: MarkdownNode): MarkdownNode[] | null {
  if (node.type !== "link" || typeof node.url !== "string") return null;
  const quoteIndex = node.url.indexOf('"');
  if (quoteIndex <= 0) return null;
  // Only split bare autolinks (link text mirrors the URL), never a labeled
  // `[text](href)` link whose label happens to differ from the href.
  const child = node.children?.length === 1 ? node.children[0] : undefined;
  if (!child || child.type !== "text" || child.value !== node.url) return null;
  const url = node.url.slice(0, quoteIndex);
  return [
    { ...node, url, children: [{ ...child, value: url }] },
    { type: "text", value: node.url.slice(quoteIndex) },
  ];
}
