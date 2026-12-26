import React from "react";
import {
  countHighlightOccurrences,
  SearchHighlightedText,
  type SessionSearchOptions,
} from "./SearchHighlight";
import {
  inlineTokenPartDisplayText,
  parseInlineTokenParts,
} from "./inlineTokenModel";

export function InlineTokenText({
  content,
  isDark = false,
  variant = "default",
  highlightQuery,
  highlightOptions,
  highlightActive = false,
  highlightActiveOccurrence,
}: {
  content: string;
  isDark?: boolean;
  variant?: "default" | "inverse";
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveOccurrence?: number;
}) {
  const parts = parseInlineTokenParts(content || "");
  let remainingActive = highlightActiveOccurrence;
  return (
    <>
      {parts.map((part, index) => {
        const displayText = inlineTokenPartDisplayText(part);
        const localActiveOccurrence = remainingActive;
        if (remainingActive !== undefined) {
          remainingActive -= countHighlightOccurrences(
            displayText,
            highlightQuery,
            highlightOptions,
          );
        }
        if (part.type === "text") {
          return (
            <React.Fragment key={`text-${index}`}>
              <SearchHighlightedText
                text={displayText}
                query={highlightQuery}
                options={highlightOptions}
                active={highlightActive}
                activeOccurrence={localActiveOccurrence}
              />
            </React.Fragment>
          );
        }
        const isFile = part.type === "file";
        return (
          <span
            key={`${part.type}-${index}`}
            title={part.value}
            style={{
              display: "inline-flex",
              alignItems: "center",
              maxWidth: "100%",
              minWidth: 0,
              boxSizing: "border-box",
              padding: "1px 6px",
              margin: "0 1px",
              borderRadius: "8px",
              whiteSpace: "pre",
              verticalAlign: "baseline",
              background: variant === "inverse"
                ? (isFile ? "rgba(59,130,246,0.10)" : "rgba(139,92,246,0.10)")
                : isFile
                  ? (isDark ? "rgba(59,130,246,0.16)" : "rgba(59,130,246,0.10)")
                  : (isDark ? "rgba(139,92,246,0.18)" : "rgba(139,92,246,0.10)"),
              color: variant === "inverse"
                ? (isFile ? "#1d4ed8" : "#7c3aed")
                : isFile
                  ? (isDark ? "#93c5fd" : "#1d4ed8")
                  : (isDark ? "#c4b5fd" : "#7c3aed"),
              border: variant === "inverse"
                ? "none"
                : "none",
            }}
          >
            <span
              style={{
                minWidth: 0,
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "pre",
              }}
            >
              <SearchHighlightedText
                text={displayText}
                query={highlightQuery}
                options={highlightOptions}
                active={highlightActive}
                activeOccurrence={localActiveOccurrence}
              />
            </span>
          </span>
        );
      })}
    </>
  );
}
