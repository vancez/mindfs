import React, { useMemo } from "react";

export type HighlightSegment = { text: string; matched: boolean };

export type SessionSearchOptions = {
  caseSensitive?: boolean;
  wholeWord?: boolean;
  regex?: boolean;
};

export type ActiveSearchHighlightMatch = {
  field: string;
  fieldIndex: number;
  occurrence: number;
  start: number;
};

export type SearchTextMatch = {
  start: number;
  length: number;
};

export type CompiledSessionSearchMatcher = {
  query: string;
  options: {
    caseSensitive: boolean;
    wholeWord: boolean;
    regex: boolean;
  };
  empty: boolean;
  error: string | null;
  needle?: string;
  lowerNeedle?: string;
  regExp?: RegExp;
  postCheckWholeWord?: boolean;
};

export const SESSION_SEARCH_HIT_CLASS = "mindfs-session-search-hit";
export const SESSION_SEARCH_HIT_ACTIVE_CLASS = "mindfs-session-search-hit-active";

const WORD_CHAR_RE = /[A-Za-z0-9_]/;

function isWordChar(ch: string | undefined): boolean {
  return Boolean(ch && WORD_CHAR_RE.test(ch));
}

function satisfiesWholeWord(text: string, start: number, end: number): boolean {
  if (end <= start) {
    return false;
  }
  const first = text[start];
  const last = text[end - 1];
  if (isWordChar(first) && start > 0 && isWordChar(text[start - 1])) {
    return false;
  }
  if (isWordChar(last) && end < text.length && isWordChar(text[end])) {
    return false;
  }
  return true;
}

export function compileSessionSearchMatcher(
  query?: string,
  options?: SessionSearchOptions,
): CompiledSessionSearchMatcher {
  const caseSensitive = Boolean(options?.caseSensitive);
  const wholeWord = Boolean(options?.wholeWord);
  const regex = Boolean(options?.regex);
  const raw = `${query || ""}`;
  const trimmed = raw.trim();
  const normalizedOptions = { caseSensitive, wholeWord, regex };
  if (!trimmed) {
    return {
      query: "",
      options: normalizedOptions,
      empty: true,
      error: null,
    };
  }
  if (regex) {
    const flags = caseSensitive ? "gm" : "gim";
    let base: RegExp;
    try {
      base = new RegExp(raw, flags);
    } catch (err) {
      return {
        query: raw,
        options: normalizedOptions,
        empty: false,
        error: err instanceof Error ? err.message : String(err),
      };
    }
    if (!wholeWord) {
      return {
        query: raw,
        options: normalizedOptions,
        empty: false,
        error: null,
        regExp: base,
      };
    }
    try {
      const boundary = "(?:\\b|(?<!\\w)(?!\\w))";
      const wrapped = new RegExp(`${boundary}(?:${raw})${boundary}`, flags);
      return {
        query: raw,
        options: normalizedOptions,
        empty: false,
        error: null,
        regExp: wrapped,
      };
    } catch {
      return {
        query: raw,
        options: normalizedOptions,
        empty: false,
        error: null,
        regExp: base,
        postCheckWholeWord: true,
      };
    }
  }
  return {
    query: trimmed,
    options: normalizedOptions,
    empty: false,
    error: null,
    needle: trimmed,
    lowerNeedle: trimmed.toLowerCase(),
  };
}

function collectSegmentMatches(
  segment: string,
  baseOffset: number,
  matcher: CompiledSessionSearchMatcher,
  out: SearchTextMatch[],
) {
  if (!segment) {
    return;
  }
  if (matcher.regExp) {
    const re = matcher.regExp;
    re.lastIndex = 0;
    try {
      let match: RegExpExecArray | null;
      while ((match = re.exec(segment)) !== null) {
        const matchedText = match[0];
        const index = match.index;
        if (matchedText.length === 0) {
          if (re.lastIndex >= segment.length) {
            break;
          }
          re.lastIndex += 1;
          continue;
        }
        const end = index + matchedText.length;
        if (
          matcher.postCheckWholeWord &&
          !satisfiesWholeWord(segment, index, end)
        ) {
          re.lastIndex = index + 1;
          continue;
        }
        out.push({ start: baseOffset + index, length: matchedText.length });
      }
    } finally {
      re.lastIndex = 0;
    }
    return;
  }
  const needle = matcher.options.caseSensitive
    ? matcher.needle || ""
    : matcher.lowerNeedle || "";
  if (!needle) {
    return;
  }
  const haystack = matcher.options.caseSensitive
    ? segment
    : segment.toLowerCase();
  const needleLength = needle.length;
  let cursor = 0;
  for (;;) {
    const index = haystack.indexOf(needle, cursor);
    if (index < 0) {
      break;
    }
    if (
      !matcher.options.wholeWord ||
      satisfiesWholeWord(segment, index, index + needleLength)
    ) {
      out.push({ start: baseOffset + index, length: needleLength });
      cursor = index + needleLength;
    } else {
      cursor = index + 1;
    }
  }
}

export function findSessionSearchMatches(
  text: string,
  matcher: CompiledSessionSearchMatcher,
  config?: { splitOnNul?: boolean },
): SearchTextMatch[] {
  const source = `${text || ""}`;
  if (!source || matcher.empty || matcher.error) {
    return [];
  }
  const matches: SearchTextMatch[] = [];
  if (config?.splitOnNul && source.includes("\0")) {
    let cursor = 0;
    while (cursor < source.length) {
      while (cursor < source.length && source.charCodeAt(cursor) === 0) {
        cursor += 1;
      }
      if (cursor >= source.length) {
        break;
      }
      let end = source.indexOf("\0", cursor);
      if (end < 0) {
        end = source.length;
      }
      collectSegmentMatches(source.slice(cursor, end), cursor, matcher, matches);
      cursor = end + 1;
    }
    return matches;
  }
  collectSegmentMatches(source, 0, matcher, matches);
  return matches;
}

export function splitHighlightedText(
  text: string,
  query?: string,
  options?: SessionSearchOptions,
): HighlightSegment[] | null {
  const source = `${text || ""}`;
  if (!source) {
    return null;
  }
  const matcher = compileSessionSearchMatcher(query, options);
  const matches = findSessionSearchMatches(source, matcher);
  if (matches.length === 0) {
    return null;
  }
  const parts: HighlightSegment[] = [];
  let cursor = 0;
  for (const match of matches) {
    if (match.start > cursor) {
      parts.push({ text: source.slice(cursor, match.start), matched: false });
    }
    parts.push({
      text: source.slice(match.start, match.start + match.length),
      matched: true,
    });
    cursor = match.start + match.length;
  }
  if (cursor < source.length) {
    parts.push({ text: source.slice(cursor), matched: false });
  }
  return parts;
}

export function countHighlightOccurrences(
  text: string,
  query?: string,
  options?: SessionSearchOptions,
): number {
  const matcher = compileSessionSearchMatcher(query, options);
  return findSessionSearchMatches(text, matcher).length;
}

export function SearchHighlightedText({
  text,
  query,
  options,
  active = false,
  activeOccurrence,
}: {
  text: string;
  query?: string;
  options?: SessionSearchOptions;
  active?: boolean;
  // Zero-based ordinal of the active match within this text. When omitted,
  // every match in an active row is highlighted as active.
  activeOccurrence?: number;
}) {
  const caseSensitive = Boolean(options?.caseSensitive);
  const wholeWord = Boolean(options?.wholeWord);
  const regex = Boolean(options?.regex);
  const parts = useMemo(
    () =>
      splitHighlightedText(text, query, {
        caseSensitive,
        wholeWord,
        regex,
      }),
    [text, query, caseSensitive, wholeWord, regex],
  );
  if (!parts) {
    return <>{text}</>;
  }
  const hitClassName = SESSION_SEARCH_HIT_CLASS;
  const activeClassName = `${SESSION_SEARCH_HIT_CLASS} ${SESSION_SEARCH_HIT_ACTIVE_CLASS}`;
  let occurrence = 0;
  return (
    <>
      {parts.map((part, index) => {
        if (!part.matched) {
          return <React.Fragment key={index}>{part.text}</React.Fragment>;
        }
        const isActive =
          active &&
          (activeOccurrence === undefined || occurrence === activeOccurrence);
        occurrence += 1;
        return (
          <mark key={index} className={isActive ? activeClassName : hitClassName}>
            {part.text}
          </mark>
        );
      })}
    </>
  );
}

// Rehype plugin: wraps query matches in rendered Markdown text nodes with the
// same <mark> highlight used by plain-text transcript rows. Inline code spans
// are highlighted like prose; fenced/indented code blocks keep their <mark>
// children for MarkdownViewer's code block renderer, except diff and mermaid
// fences which render diagrams/diffs rather than plain code text.
const SKIPPED_TAGS = new Set([
  "script",
  "style",
  "svg",
  "textarea",
  "kbd",
  "mark",
]);

function elementClassNames(node: any): string[] {
  const raw = node?.properties?.className;
  if (Array.isArray(raw)) {
    return raw.map((value) => `${value}`);
  }
  if (typeof raw === "string") {
    return raw.split(/\s+/).filter(Boolean);
  }
  return [];
}

function shouldSkipHighlightElement(node: any): boolean {
  if (!node || node.type !== "element") {
    return false;
  }
  const tag = `${node.tagName || ""}`.toLowerCase();
  if (SKIPPED_TAGS.has(tag)) {
    return true;
  }
  // KaTeX lays out formulas with tightly coupled spans; inserting <mark>
  // nodes inside them breaks the math layout.
  return elementClassNames(node).some((name) => name.startsWith("katex"));
}

type HighlightState = {
  counter: { count: number };
  activeAll: boolean;
  activeOccurrence?: number;
};

function isHighlightableCodeBlockPre(node: any): boolean {
  const children = Array.isArray(node?.children) ? node.children : [];
  const code = children.length === 1 ? children[0] : null;
  if (
    !code ||
    code.type !== "element" ||
    `${code.tagName || ""}`.toLowerCase() !== "code"
  ) {
    return false;
  }
  const classes = elementClassNames(code);
  return (
    !classes.includes("language-diff") && !classes.includes("language-mermaid")
  );
}

function highlightHastNode(
  node: any,
  matcher: CompiledSessionSearchMatcher,
  state: HighlightState,
) {
  if (!node || !Array.isArray(node.children)) {
    return;
  }
  if (
    node.type === "element" &&
    `${node.tagName || ""}`.toLowerCase() === "pre"
  ) {
    if (!isHighlightableCodeBlockPre(node)) {
      return;
    }
  } else if (shouldSkipHighlightElement(node)) {
    return;
  }
  const nextChildren: any[] = [];
  for (const child of node.children) {
    if (child?.type === "text" && typeof child.value === "string") {
      const value = child.value;
      const matches = findSessionSearchMatches(value, matcher);
      if (matches.length === 0) {
        nextChildren.push(child);
        continue;
      }
      let cursor = 0;
      for (const match of matches) {
        if (match.start > cursor) {
          nextChildren.push({
            type: "text",
            value: value.slice(cursor, match.start),
          });
        }
        const occurrence = state.counter.count;
        state.counter.count += 1;
        const isActive =
          state.activeAll ||
          (state.activeOccurrence !== undefined &&
            occurrence === state.activeOccurrence);
        nextChildren.push({
          type: "element",
          tagName: "mark",
          properties: {
            className: isActive
              ? [SESSION_SEARCH_HIT_CLASS, SESSION_SEARCH_HIT_ACTIVE_CLASS]
              : [SESSION_SEARCH_HIT_CLASS],
          },
          children: [
            {
              type: "text",
              value: value.slice(match.start, match.start + match.length),
            },
          ],
        });
        cursor = match.start + match.length;
      }
      if (cursor < value.length) {
        nextChildren.push({ type: "text", value: value.slice(cursor) });
      }
      continue;
    }
    highlightHastNode(child, matcher, state);
    nextChildren.push(child);
  }
  node.children = nextChildren;
}

export function rehypeHighlightSessionSearch(options?: {
  query?: string;
  active?: boolean;
  activeOccurrence?: number;
  caseSensitive?: boolean;
  wholeWord?: boolean;
  regex?: boolean;
}) {
  const matcher = compileSessionSearchMatcher(options?.query, {
    caseSensitive: options?.caseSensitive,
    wholeWord: options?.wholeWord,
    regex: options?.regex,
  });
  const hasActiveOccurrence = typeof options?.activeOccurrence === "number";
  const state: HighlightState = {
    counter: { count: 0 },
    activeAll: Boolean(options?.active) && !hasActiveOccurrence,
    activeOccurrence: hasActiveOccurrence ? options?.activeOccurrence : undefined,
  };
  return (tree: any) => {
    if (matcher.empty || matcher.error) {
      return;
    }
    highlightHastNode(tree, matcher, state);
  };
}
