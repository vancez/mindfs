import React, { useMemo } from "react";

export type HighlightSegment = { text: string; matched: boolean };

export const SESSION_SEARCH_HIT_CLASS = "mindfs-session-search-hit";
export const SESSION_SEARCH_HIT_ACTIVE_CLASS = "mindfs-session-search-hit-active";

export function splitHighlightedText(
  text: string,
  query?: string,
): HighlightSegment[] | null {
  const source = `${text || ""}`;
  const needle = `${query || ""}`.trim();
  if (!source || !needle) {
    return null;
  }
  const lowerSource = source.toLowerCase();
  const lowerNeedle = needle.toLowerCase();
  const parts: HighlightSegment[] = [];
  let cursor = 0;
  for (;;) {
    const index = lowerSource.indexOf(lowerNeedle, cursor);
    if (index < 0) {
      break;
    }
    if (index > cursor) {
      parts.push({ text: source.slice(cursor, index), matched: false });
    }
    parts.push({ text: source.slice(index, index + needle.length), matched: true });
    cursor = index + needle.length;
  }
  if (parts.length === 0) {
    return null;
  }
  if (cursor < source.length) {
    parts.push({ text: source.slice(cursor), matched: false });
  }
  return parts;
}

export function countHighlightOccurrences(text: string, query?: string): number {
  const parts = splitHighlightedText(text, query);
  if (!parts) return 0;
  let count = 0;
  for (const part of parts) {
    if (part.matched) count += 1;
  }
  return count;
}

export function SearchHighlightedText({
  text,
  query,
  active = false,
  activeOccurrence,
}: {
  text: string;
  query?: string;
  active?: boolean;
  // Zero-based ordinal of the active match within this text. When omitted,
  // every match in an active row is highlighted as active.
  activeOccurrence?: number;
}) {
  const parts = useMemo(
    () => splitHighlightedText(text, query),
    [text, query],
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
  needle: string,
  lowerNeedle: string,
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
      const lower = value.toLowerCase();
      let cursor = 0;
      let index = lower.indexOf(lowerNeedle, cursor);
      if (index < 0) {
        nextChildren.push(child);
        continue;
      }
      while (index >= 0) {
        if (index > cursor) {
          nextChildren.push({ type: "text", value: value.slice(cursor, index) });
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
            { type: "text", value: value.slice(index, index + needle.length) },
          ],
        });
        cursor = index + needle.length;
        index = lower.indexOf(lowerNeedle, cursor);
      }
      if (cursor < value.length) {
        nextChildren.push({ type: "text", value: value.slice(cursor) });
      }
      continue;
    }
    highlightHastNode(child, needle, lowerNeedle, state);
    nextChildren.push(child);
  }
  node.children = nextChildren;
}

export function rehypeHighlightSessionSearch(options?: {
  query?: string;
  active?: boolean;
  activeOccurrence?: number;
}) {
  const needle = `${options?.query || ""}`.trim();
  const lowerNeedle = needle.toLowerCase();
  const hasActiveOccurrence = typeof options?.activeOccurrence === "number";
  const state: HighlightState = {
    counter: { count: 0 },
    activeAll: Boolean(options?.active) && !hasActiveOccurrence,
    activeOccurrence: hasActiveOccurrence ? options?.activeOccurrence : undefined,
  };
  return (tree: any) => {
    if (!needle || !lowerNeedle) {
      return;
    }
    highlightHastNode(tree, needle, lowerNeedle, state);
  };
}
