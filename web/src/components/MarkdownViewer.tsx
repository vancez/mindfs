import React, { createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import remarkCjkFriendly from "remark-cjk-friendly/parseOnly";
import remarkCjkFriendlyGfmStrikethrough from "remark-cjk-friendly-gfm-strikethrough/parseOnly";
import remarkMath from "remark-math";
import rehypeKatex from "rehype-katex";
import rehypeRaw from "rehype-raw";
import rehypeSanitize, { defaultSchema } from "rehype-sanitize";
import { copyText } from "../services/clipboard";
import { fetchProofProtectedBlob } from "../services/file";
import { openExternalURL } from "../services/platformNavigation";
import { useI18n } from "../i18n";
import { buildDiffCodeRows, type DiffCodeRow } from "./gitDiffModel";
import { extractMarkdownOutline } from "./markdownOutline";
import { remarkRepairAutolinks } from "./markdownAutolinks";
import {
  isExternalHref,
  isSafeDataImageUrl,
  rehypeNormalizeLocalLinks,
  resolveMarkdownHref,
  transformMarkdownUrl,
} from "./markdownLinks";
import { scrollElementIntoCenter } from "../services/fileNavigation";

const EMPTY_OUTLINE: ReturnType<typeof extractMarkdownOutline> = [];
import { DiagramPreview } from "./DiagramPreview";
import { ImagePreview } from "./ImagePreview";
import {
  highlightCodeToHtml,
  renderHighlightedCodeWithMarks,
  type CodeMarkSpan,
} from "./codeHighlight";
import {
  SESSION_SEARCH_HIT_ACTIVE_CLASS,
  rehypeHighlightSessionSearch,
  type SessionSearchOptions,
} from "./SearchHighlight";
import { normalizeMarkdownMathDelimiters } from "./markdownMathDelimiters";
import { shouldScrollMarkdownTarget } from "./markdownTargetScroll";
import "katex/dist/katex.min.css";

const monoFontFamily = [
  '"SFMono-Regular"',
  '"Cascadia Mono"',
  '"Sarasa Mono SC"',
  '"Noto Sans Mono CJK SC"',
  '"Source Han Mono SC"',
  'Menlo',
  'Monaco',
  '"Courier New"',
  'monospace',
].join(", ");

let mermaidInitialized = false;
let mermaidRenderId = 0;
let mermaidModulePromise: Promise<typeof import("mermaid")> | null = null;

async function getMermaid() {
  if (!mermaidModulePromise) {
    mermaidModulePromise = import("mermaid");
  }
  const mod = await mermaidModulePromise;
  return mod.default;
}

async function ensureMermaidInitialized() {
  const mermaid = await getMermaid();
  if (mermaidInitialized) return;
  mermaid.initialize({
    startOnLoad: false,
    securityLevel: "strict",
    theme: "default",
    suppressErrorRendering: true,
  });
  mermaidInitialized = true;
}

/**
 * mermaid 11.x 无法解析 flowchart 节点标签里的裸竖线（`B[|μ|]` 会报
 * "Syntax error in text"，`|` 被当成边标签分隔符）。这里仅对 flowchart/graph
 * 中未加引号的 `[]` 标签做引号包裹；已引号/含引号/其他图类型的输入原样保留。
 */
function makeMermaidSafe(source: string): string {
  if (!/^\s*(flowchart|graph)\b/m.test(source)) return source;
  return source.replace(
    /\b([A-Za-z_][\w-]*)\[([^\[\]"]*\|[^\[\]"]*)\]/g,
    (_, id, label) => `${id}["${label}"]`,
  );
}

function MermaidBlock({ chart }: { chart: string }) {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState(false);
  const blockRef = useRef<HTMLDivElement>(null);
  const [previewHeight, setPreviewHeight] = useState(0);
  const [svg, setSvg] = useState("");
  const [error, setError] = useState("");

  useEffect(() => {
    let cancelled = false;

    const renderChart = async () => {
      const source = makeMermaidSafe(chart.trim());
      if (!source) {
        setSvg("");
        setError("");
        return;
      }

      await ensureMermaidInitialized();
      const mermaid = await getMermaid();
      const renderId = `mindfs-mermaid-${mermaidRenderId += 1}`;

      try {
        const { svg: renderedSvg } = await mermaid.render(renderId, source);
        if (!cancelled) {
          setSvg(renderedSvg);
          setError("");
        }
      } catch (err) {
        if (!cancelled) {
          setSvg("");
          setError(err instanceof Error ? err.message : "Failed to render Mermaid diagram.");
        }
      }
    };

    void renderChart();

    return () => {
      cancelled = true;
    };
  }, [chart]);

  if (error) {
    return (
      <pre
        style={{
          width: "100%",
          boxSizing: "border-box",
          background: "rgba(127, 29, 29, 0.05)",
          color: "#991b1b",
          padding: "16px",
          borderRadius: "10px",
          overflow: "auto",
          border: "1px solid rgba(239, 68, 68, 0.25)",
          fontFamily: monoFontFamily,
          fontSize: "13px",
          margin: "1.5em 0",
          lineHeight: "1.6",
          whiteSpace: "pre-wrap",
        }}
      >
        {`Mermaid render error\n\n${error}\n\n${chart}`}
      </pre>
    );
  }

  return (
    <div
      ref={blockRef}
      style={{
        position: "relative",
        width: "100%",
        minHeight: expanded ? previewHeight : undefined,
        boxSizing: "border-box",
        background: "rgba(0,0,0,0.02)",
        padding: "16px",
        borderRadius: "10px",
        overflow: "auto",
        border: "1px solid var(--border-color)",
        margin: "1.5em 0",
      }}
    >
      {svg ? (
        <>
          <button type="button" className="diagram-expand" aria-label={t("diagram.expand")} title={t("diagram.expand")} onClick={() => {
            setPreviewHeight(blockRef.current?.getBoundingClientRect().height || 0);
            setExpanded(true);
          }}>
            <svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M8 3H3v5M16 3h5v5M21 16v5h-5M3 16v5h5" />
              <path d="m3 3 6 6m12-6-6 6m6 12-6-6M3 21l6-6" />
            </svg>
          </button>
          {expanded ? <DiagramPreview svg={svg} onClose={() => setExpanded(false)} /> : (
            <div
              dangerouslySetInnerHTML={{ __html: svg }}
              style={{ minWidth: "fit-content" }}
            />
          )}
        </>
      ) : (
        <div style={{ color: "var(--text-secondary)", fontSize: "14px" }}>Rendering Mermaid diagram...</div>
      )}
    </div>
  );
}

function diffCodeRowPrefix(kind: DiffCodeRow["kind"]): string {
  if (kind === "add") return "+";
  if (kind === "del") return "-";
  if (kind === "ctx") return " ";
  return "";
}

function diffCodeRowStyle(kind: DiffCodeRow["kind"]): { background: string; color: string } {
  if (kind === "add") {
    return { background: "rgba(34, 197, 94, 0.14)", color: "#166534" };
  }
  if (kind === "del") {
    return { background: "rgba(239, 68, 68, 0.14)", color: "#991b1b" };
  }
  if (kind === "hunk") {
    return { background: "rgba(59, 130, 246, 0.10)", color: "#1d4ed8" };
  }
  if (kind === "meta") {
    return { background: "rgba(100, 116, 139, 0.10)", color: "#475569" };
  }
  return { background: "transparent", color: "inherit" };
}

function diffCodeSegmentBackground(rowKind: DiffCodeRow["kind"], segmentKind: "ctx" | "add" | "del"): string {
  if (rowKind === "add" && segmentKind === "add") {
    return "rgba(22, 163, 74, 0.22)";
  }
  if (rowKind === "del" && segmentKind === "del") {
    return "rgba(220, 38, 38, 0.22)";
  }
  return "transparent";
}

function renderDiffCode(rawContent: string) {
  const rows = buildDiffCodeRows(rawContent);
  return rows.map((row, index) => {
    const { background, color } = diffCodeRowStyle(row.kind);
    const prefix = diffCodeRowPrefix(row.kind);
    const content = row.segments?.length
      ? row.segments.map((segment, segmentIndex) => (
        <span
          key={`${segmentIndex}-${segment.kind}-${segment.text}`}
          style={{
            background: diffCodeSegmentBackground(row.kind, segment.kind),
            borderRadius: segment.kind === "ctx" ? 0 : "3px",
          }}
        >
          {segment.text}
        </span>
      ))
      : row.text || " ";

    return (
      <span
        key={`${index}-${row.kind}-${row.text}`}
        style={{
          display: "block",
          margin: "0 -8px",
          padding: "0 8px",
          background,
          color,
        }}
      >
        {prefix}{content}
      </span>
    );
  });
}

// Fenced/indented code blocks arrive as React children whose text may already
// be wrapped in session-search <mark> elements by the rehype plugin. Flatten
// them back to raw code plus plain mark ranges so Prism can re-render the code
// with syntax colors and the same highlight spans.
function flattenCodeChildren(children: React.ReactNode): {
  text: string;
  marks: CodeMarkSpan[];
} {
  let text = "";
  const marks: CodeMarkSpan[] = [];
  const visit = (node: React.ReactNode) => {
    if (node === null || node === undefined || typeof node === "boolean") {
      return;
    }
    if (typeof node === "string" || typeof node === "number") {
      text += String(node);
      return;
    }
    if (Array.isArray(node)) {
      node.forEach(visit);
      return;
    }
    if (React.isValidElement(node)) {
      const props = node.props as any;
      if (node.type === "mark") {
        const classNames = Array.isArray(props.className)
          ? props.className.map(String)
          : String(props.className || "").split(/\s+/);
        const start = text.length;
        visit(props.children);
        const end = text.length;
        marks.push({
          start,
          end,
          active: classNames.includes(SESSION_SEARCH_HIT_ACTIVE_CLASS),
        });
        return;
      }
      visit(props.children);
    }
  };
  visit(children);
  return { text, marks };
}

function MarkdownCodeBlock({
  className,
  rawContent,
  language,
  sourceLineProps,
  searchMarks,
}: {
  className: string;
  rawContent: string;
  language: string;
  sourceLineProps: Record<string, unknown>;
  searchMarks?: CodeMarkSpan[];
}) {
  const { t } = useI18n();
  const [copyState, setCopyState] = useState<"idle" | "copied" | "failed">("idle");
  const resetTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (resetTimerRef.current) {
        window.clearTimeout(resetTimerRef.current);
      }
    };
  }, []);

  const highlightedHtml = useMemo(() => {
    if (!language || language === "diff") return "";
    return highlightCodeToHtml(rawContent, language);
  }, [language, rawContent]);

  const hasSearchMarks = Boolean(searchMarks && searchMarks.length > 0);
  const searchMarksKey = hasSearchMarks
    ? searchMarks!
        .map((mark) => `${mark.start}:${mark.end}:${mark.active ? 1 : 0}`)
        .join(",")
    : "";
  const markedCode = useMemo(() => {
    if (!hasSearchMarks) {
      return null;
    }
    return renderHighlightedCodeWithMarks(rawContent, language, searchMarks || []);
    // The serialized key captures every mark span and active flag.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasSearchMarks, rawContent, language, searchMarksKey]);

  const handleCopy = () => {
    if (resetTimerRef.current) {
      window.clearTimeout(resetTimerRef.current);
    }
    void copyText(rawContent)
      .then(() => {
        setCopyState("copied");
      })
      .catch(() => {
        setCopyState("failed");
      })
      .finally(() => {
        resetTimerRef.current = window.setTimeout(() => {
          setCopyState("idle");
          resetTimerRef.current = null;
        }, 1200);
      });
  };

  const isCopied = copyState === "copied";
  const isFailed = copyState === "failed";

  return (
    <div
      {...sourceLineProps}
      style={{
        position: "relative",
        width: "100%",
        boxSizing: "border-box",
        margin: "1.5em 0",
      }}
    >
      <button
        type="button"
        onClick={handleCopy}
        aria-label={isCopied ? t("markdown.codeCopied") : t("markdown.copyCode")}
        title={isCopied ? t("markdown.copied") : isFailed ? t("markdown.copyFailed") : t("markdown.copyCode")}
        style={{
          position: "absolute",
          top: "4px",
          right: "4px",
          zIndex: 1,
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          width: "24px",
          height: "24px",
          borderRadius: "6px",
          border: "none",
          background: "transparent",
          color: isFailed ? "#b91c1c" : "#2563eb",
          cursor: "pointer",
          opacity: isFailed ? 1 : 0.5,
          padding: 0,
        }}
      >
        {isCopied ? (
          <span
            aria-hidden="true"
            style={{
              fontSize: "13px",
              fontWeight: 800,
              lineHeight: 1,
            }}
          >
            ✓
          </span>
        ) : (
          <svg
            xmlns="http://www.w3.org/2000/svg"
            aria-hidden="true"
            width="14"
            height="14"
            viewBox="0 0 24 24"
          >
            <path
              fill="currentColor"
              d="M20 2H10c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2m0 12H10V4h10z"
            />
            <path
              fill="currentColor"
              d="M14 20H4V10h2V8H4c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2v-2h-2z"
            />
          </svg>
        )}
      </button>
      <pre
        className={className}
        style={{
          width: "100%",
          boxSizing: "border-box",
          background: "var(--mindfs-code-bg, #f8fafc)",
          color: "var(--mindfs-code-text, var(--text-primary))",
          padding: "16px",
          borderRadius: "10px",
          overflow: "auto",
          border: "1px solid var(--mindfs-code-border, var(--border-color))",
          fontFamily: monoFontFamily,
          fontSize: "13px",
          margin: 0,
          lineHeight: "1.6",
          whiteSpace: "pre",
          tabSize: 2 as any,
          fontVariantLigatures: "none",
          boxShadow: "none",
        }}
      >
        {language === "diff" ? (
          <code
            className={className}
            style={{
              display: "block",
              textShadow: "none",
              fontFamily: monoFontFamily,
              tabSize: 2 as any,
              fontVariantLigatures: "none",
              whiteSpace: "pre",
              border: "none",
              background: "transparent",
            }}
          >
            {renderDiffCode(rawContent)}
          </code>
        ) : hasSearchMarks ? (
          <code
            className={className}
            style={{
              display: "block",
              textShadow: "none",
              fontFamily: monoFontFamily,
              tabSize: 2 as any,
              fontVariantLigatures: "none",
              whiteSpace: "pre",
              border: "none",
              background: "transparent",
            }}
          >
            {markedCode}
          </code>
        ) : highlightedHtml ? (
          <code
            className={className}
            dangerouslySetInnerHTML={{ __html: highlightedHtml }}
            style={{ display: "block", textShadow: "none", fontFamily: monoFontFamily, border: "none", background: "transparent" }}
          />
        ) : (
          <code
            className={className}
            style={{
              display: "block",
              textShadow: "none",
              fontFamily: monoFontFamily,
              tabSize: 2 as any,
              fontVariantLigatures: "none",
              whiteSpace: "pre",
              border: "none",
              background: "transparent",
            }}
          >
            {rawContent}
          </code>
        )}
      </pre>
    </div>
  );
}

function isDirectImageSrc(src: string): boolean {
  return /^(https?:|blob:)/i.test(src) || isSafeDataImageUrl(src);
}

const markdownSanitizeSchema = {
  ...defaultSchema,
  protocols: {
    ...defaultSchema.protocols,
    href: [...(defaultSchema.protocols?.href || []), "file"],
    src: [...(defaultSchema.protocols?.src || []), "file", "data", "blob"],
  },
  attributes: {
    ...defaultSchema.attributes,
    p: [...(defaultSchema.attributes?.p || []), "align"],
    img: [...(defaultSchema.attributes?.img || []), "alt", "title", "width"],
  },
};

const MarkdownLinkContext = createContext(false);

export type FileLinkSchemeOpener = (resolvedPath: string, rootId?: string) => boolean;
export const FileLinkSchemeContext = createContext<FileLinkSchemeOpener | null>(null);

function MarkdownImage({
  src = "",
  alt = "",
  title,
  width,
  currentPath = "",
  root,
  onFileClick,
}: {
  src?: string;
  alt?: string;
  title?: string;
  width?: number | string;
  currentPath?: string;
  root?: string;
  onFileClick?: (path: string) => void;
}) {
  const isInsideLink = useContext(MarkdownLinkContext);
  const trimmedSrc = src.trim();
  const isDirect = isDirectImageSrc(trimmedSrc);
  const isExternal = isExternalHref(trimmedSrc);
  const resolvedFilePath = useMemo(() => {
    if (!trimmedSrc || isDirect) return "";
    return resolveMarkdownHref(currentPath, trimmedSrc);
  }, [currentPath, isDirect, trimmedSrc]);

  const [resolvedSrc, setResolvedSrc] = useState(() => (
    isDirect ? trimmedSrc : ""
  ));
  const [loadFailed, setLoadFailed] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);

  useEffect(() => {
    setPreviewOpen(false);
  }, [src, root, currentPath]);

  useEffect(() => {
    let cancelled = false;
    let objectURL = "";
    setLoadFailed(false);

    async function loadImage() {
      if (!trimmedSrc) {
        setResolvedSrc("");
        return;
      }

      if (isDirect) {
        setResolvedSrc(trimmedSrc);
        return;
      }

      if (!root) {
        setResolvedSrc(/^file:/i.test(trimmedSrc) ? "" : trimmedSrc);
        return;
      }

      try {
        if (!resolvedFilePath) {
          setResolvedSrc("");
          return;
        }
        const blob = await fetchProofProtectedBlob({ rootId: root, path: resolvedFilePath });
        if (cancelled) return;
        objectURL = URL.createObjectURL(blob);
        setResolvedSrc(objectURL);
      } catch {
        if (!cancelled) {
          setResolvedSrc("");
        }
      }
    }

    void loadImage();

    return () => {
      cancelled = true;
      if (objectURL) {
        URL.revokeObjectURL(objectURL);
      }
    };
  }, [isDirect, resolvedFilePath, root, trimmedSrc]);

  if (!resolvedSrc || loadFailed) {
    const fallbackText =
      alt || title || (/^data:/i.test(trimmedSrc) ? "image" : src);
    return (
      <span
        style={{
          display: "inline-block",
          color: "var(--text-secondary)",
          fontSize: "13px",
        }}
      >
        {fallbackText}
      </span>
    );
  }

  const canOpenLocalFile = !isInsideLink && Boolean(onFileClick && resolvedFilePath);
  const canOpenExternal = !isInsideLink && isExternal;
  const canPreviewInline = !isInsideLink && !canOpenLocalFile && !canOpenExternal && Boolean(resolvedSrc);
  const isInteractive = canOpenLocalFile || canOpenExternal || canPreviewInline;

  const handleOpen = (event: React.SyntheticEvent<HTMLImageElement>) => {
    if (!isInteractive) return;
    if (event.currentTarget.closest("a")) return;
    event.preventDefault();
    event.stopPropagation();
    if (canOpenLocalFile) {
      onFileClick?.(resolvedFilePath);
    } else if (canOpenExternal) {
      openExternalURL(trimmedSrc);
    } else if (canPreviewInline) {
      setPreviewOpen(true);
    }
  };

  const handleKeyDown = (event: React.KeyboardEvent<HTMLImageElement>) => {
    if (event.key !== "Enter" && event.key !== " ") return;
    handleOpen(event);
  };

  return (
    <>
      <img
        src={resolvedSrc}
        alt={alt}
        title={title || (isInteractive ? alt || resolvedFilePath || (canOpenExternal ? trimmedSrc : undefined) : undefined)}
        width={width}
        onError={() => setLoadFailed(true)}
        onClick={isInteractive ? handleOpen : undefined}
        onKeyDown={isInteractive ? handleKeyDown : undefined}
        role={isInteractive ? "button" : undefined}
        tabIndex={isInteractive ? 0 : undefined}
        style={isInteractive ? { cursor: "pointer" } : undefined}
      />
      {previewOpen ? (
        <ImagePreview
          src={resolvedSrc}
          alt={alt}
          title={title || alt || undefined}
          onClose={() => setPreviewOpen(false)}
        />
      ) : null}
    </>
  );
}

function MarkdownViewerInner({
  content,
  currentPath = "",
  root,
  onFileClick,
  targetLine,
  targetLineNonce,
  contentRef,
  scrollContainerRef,
  isVisible = true,
  compactOutline = false,
  showOutline = false,
  highlightQuery = "",
  highlightOptions,
  highlightActive = false,
  highlightActiveOccurrence,
}: {
  content: string;
  currentPath?: string;
  root?: string;
  onFileClick?: (path: string) => void;
  targetLine?: number;
  targetLineNonce?: number;
  contentRef?: React.RefObject<HTMLDivElement | null>;
  scrollContainerRef?: React.RefObject<HTMLDivElement | null>;
  isVisible?: boolean;
  compactOutline?: boolean;
  showOutline?: boolean;
  highlightQuery?: string;
  highlightOptions?: SessionSearchOptions;
  highlightActive?: boolean;
  highlightActiveOccurrence?: number;
}) {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement | null>(null);
  const onFileClickRef = useRef(onFileClick);
  const openFileLinkWithScheme = useContext(FileLinkSchemeContext);
  const openFileLinkWithSchemeRef = useRef(openFileLinkWithScheme);
  const lastScrolledKeyRef = useRef("");
  const lastScrolledTargetAvailableRef = useRef(false);
  const sourceLineSelector = useMemo(() => {
    if (!targetLine || targetLine < 1) return "";
    return "[data-source-line]";
  }, [targetLine]);
  const normalizedContent = useMemo(() => normalizeMarkdownMathDelimiters(content), [content]);
  const contentLineCount = useMemo(() => {
    let count = 1;
    for (let i = 0; i < normalizedContent.length; i += 1) {
      if (normalizedContent.charCodeAt(i) === 10) count += 1;
    }
    return count;
  }, [normalizedContent]);
  const normalizedSearchQuery = useMemo(
    () => (highlightOptions?.regex ? highlightQuery : highlightQuery.trim()),
    [highlightQuery, highlightOptions?.regex],
  );
  const highlightCaseSensitive = Boolean(highlightOptions?.caseSensitive);
  const highlightWholeWord = Boolean(highlightOptions?.wholeWord);
  const highlightRegex = Boolean(highlightOptions?.regex);
  const outline = useMemo(
    () => (showOutline ? extractMarkdownOutline(normalizedContent) : EMPTY_OUTLINE),
    [normalizedContent, showOutline],
  );
  const headingsByLine = useMemo(
    () => new Map(outline.map((item) => [item.sourceLine, item])),
    [outline],
  );
  const [activeHeadingId, setActiveHeadingId] = useState("");
  const [isOutlineCollapsed, setIsOutlineCollapsed] = useState(compactOutline);
  const forcedActiveHeadingRef = useRef<string | null>(null);

  useEffect(() => {
    onFileClickRef.current = onFileClick;
  }, [onFileClick]);

  useEffect(() => {
    openFileLinkWithSchemeRef.current = openFileLinkWithScheme;
  }, [openFileLinkWithScheme]);

  useEffect(() => {
    if (compactOutline) setIsOutlineCollapsed(true);
  }, [compactOutline]);

  useEffect(() => {
    if (!compactOutline || isOutlineCollapsed) return;
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setIsOutlineCollapsed(true);
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [compactOutline, isOutlineCollapsed]);

  useEffect(() => {
    if (contentRef) {
      contentRef.current = containerRef.current;
    }
  }, [contentRef, content]);

  useEffect(() => {
    if (!isVisible || !targetLine || targetLine < 1 || !containerRef.current || !sourceLineSelector) {
      return;
    }
    const scrollKey = `${targetLine}:${targetLineNonce ?? ""}`;
    const targetAvailable = targetLine <= contentLineCount;
    if (
      !shouldScrollMarkdownTarget(
        lastScrolledKeyRef.current,
        scrollKey,
        lastScrolledTargetAvailableRef.current,
        targetAvailable,
      )
    ) {
      return;
    }
    let cancelled = false;
    let frame1 = 0;
    let frame2 = 0;
    const scrollToTarget = (): boolean => {
      if (cancelled || !containerRef.current) return false;
      const elements = Array.from(containerRef.current.querySelectorAll<HTMLElement>(sourceLineSelector));
      if (elements.length === 0) return false;
      let target: HTMLElement | null = null;
      for (const el of elements) {
        const line = Number.parseInt(el.dataset.sourceLine || "", 10);
        if (!Number.isFinite(line)) continue;
        if (line <= targetLine) {
          target = el;
          continue;
        }
        break;
      }
      return scrollElementIntoCenter(target || elements[0], scrollContainerRef?.current);
    };
    const didSyncScroll = scrollToTarget();
    frame1 = window.requestAnimationFrame(() => {
      const didFrame1Scroll = scrollToTarget();
      frame2 = window.requestAnimationFrame(() => {
        const didFrame2Scroll = scrollToTarget();
        if (!cancelled && (didSyncScroll || didFrame1Scroll || didFrame2Scroll)) {
          lastScrolledKeyRef.current = scrollKey;
          lastScrolledTargetAvailableRef.current = targetAvailable;
        }
      });
    });
    return () => {
      cancelled = true;
      window.cancelAnimationFrame(frame1);
      window.cancelAnimationFrame(frame2);
    };
  }, [content, contentLineCount, isVisible, scrollContainerRef, sourceLineSelector, targetLine, targetLineNonce]);

  useEffect(() => {
    if (!isVisible || !showOutline || outline.length === 0 || !containerRef.current) {
      setActiveHeadingId("");
      return;
    }
    const container = containerRef.current;
    if (!container.querySelector("[data-markdown-heading]")) return;

    let scrollParent: HTMLElement | Window = scrollContainerRef?.current || window;
    if (!scrollContainerRef?.current) {
      let parent = container.parentElement;
      while (parent) {
        const overflowY = window.getComputedStyle(parent).overflowY;
        if (overflowY === "auto" || overflowY === "scroll") {
          scrollParent = parent;
          break;
        }
        parent = parent.parentElement;
      }
    }

    let frame = 0;
    const updateActiveHeading = () => {
      window.cancelAnimationFrame(frame);
      frame = window.requestAnimationFrame(() => {
        // ReactMarkdown may replace heading nodes after this effect is installed,
        // so always read the live DOM instead of retaining a stale NodeList.
        const headingElements = Array.from(container.querySelectorAll<HTMLElement>("[data-markdown-heading]"));
        if (headingElements.length === 0) return;
        const forcedActive = forcedActiveHeadingRef.current;
        if (forcedActive) {
          setActiveHeadingId(forcedActive);
          return;
        }
        const top = (scrollParent instanceof Window ? 24 : scrollParent.getBoundingClientRect().top + 24) + 2;
        let active = headingElements[0];
        for (const heading of headingElements) {
          if (heading.getBoundingClientRect().top <= top) active = heading;
          else break;
        }
        setActiveHeadingId(active.id);
      });
    };
    updateActiveHeading();
    const resizeObserver = typeof ResizeObserver === "undefined"
      ? null
      : new ResizeObserver(updateActiveHeading);
    resizeObserver?.observe(container);
    const resumeScrollTracking = () => {
      forcedActiveHeadingRef.current = null;
    };
    scrollParent.addEventListener("wheel", resumeScrollTracking, { passive: true });
    scrollParent.addEventListener("touchstart", resumeScrollTracking, { passive: true });
    scrollParent.addEventListener("pointerdown", resumeScrollTracking, { passive: true });
    scrollParent.addEventListener("scroll", updateActiveHeading, { passive: true });
    window.addEventListener("resize", updateActiveHeading);
    return () => {
      window.cancelAnimationFrame(frame);
      resizeObserver?.disconnect();
      scrollParent.removeEventListener("wheel", resumeScrollTracking);
      scrollParent.removeEventListener("touchstart", resumeScrollTracking);
      scrollParent.removeEventListener("pointerdown", resumeScrollTracking);
      scrollParent.removeEventListener("scroll", updateActiveHeading);
      window.removeEventListener("resize", updateActiveHeading);
    };
  }, [isVisible, outline, scrollContainerRef, showOutline]);

  const getSourceLineProps = (node: any): Record<string, string> => {
    const line = node?.position?.start?.line;
    if (!Number.isFinite(line)) return {};
    return { "data-source-line": String(line) };
  };

  const getHeadingProps = (node: any): Record<string, string> => {
    const sourceProps = getSourceLineProps(node);
    const sourceLine = Number.parseInt(sourceProps["data-source-line"] || "", 10);
    const item = headingsByLine.get(sourceLine);
    return item
      ? { ...sourceProps, id: item.id, "data-markdown-heading": "true" }
      : sourceProps;
  };

  const hasFileClick = Boolean(onFileClick);
  const handleOpenFile = useCallback((path: string) => {
    onFileClickRef.current?.(path);
  }, []);
  // Component types must not change with each streamed chunk: that remounts
  // unchanged paragraphs, images, and code blocks instead of updating them.
  const markdownComponents = useMemo<NonNullable<React.ComponentProps<typeof ReactMarkdown>["components"]>>(() => ({
          h1: ({ node, ...props }: any) => (
            <h1 style={{ fontSize: "24px", marginTop: 0 }} {...getHeadingProps(node)} {...props} />
          ),
          h2: ({ node, ...props }: any) => (
            <h2 style={{ fontSize: "20px" }} {...getHeadingProps(node)} {...props} />
          ),
          h3: ({ node, ...props }: any) => (
            <h3 style={{ fontSize: "17px", marginTop: "1.25em" }} {...getHeadingProps(node)} {...props} />
          ),
          h4: ({ node, ...props }: any) => <h4 {...getHeadingProps(node)} {...props} />,
          h5: ({ node, ...props }: any) => <h5 {...getHeadingProps(node)} {...props} />,
          h6: ({ node, ...props }: any) => <h6 {...getHeadingProps(node)} {...props} />,
          p: ({ node, ...props }: any) => (
            <p style={{ margin: "0 0 1em", whiteSpace: "pre-wrap" }} {...getSourceLineProps(node)} {...props} />
          ),
          ul: ({ node, ...props }: any) => (
            <ul style={{ margin: "0 0 1em", paddingLeft: "1.4em" }} {...getSourceLineProps(node)} {...props} />
          ),
          ol: ({ node, ...props }: any) => (
            <ol style={{ margin: "0 0 1em", paddingLeft: "1.4em" }} {...getSourceLineProps(node)} {...props} />
          ),
          li: (props) => (
            <li style={{ margin: "0.2em 0" }} {...props} />
          ),
          img: ({ src, alt, title, width }) => (
            <MarkdownImage
              src={src}
              alt={alt}
              title={title}
              width={width}
              currentPath={currentPath}
              root={root}
              onFileClick={hasFileClick ? handleOpenFile : undefined}
            />
          ),
          a: ({ node: _node, href = "", children, ...props }: any) => {
            if (!href || href.startsWith("#") || isExternalHref(href) || !hasFileClick) {
              const shouldOpenExternally = isExternalHref(href);
              return (
                <a
                  {...props}
                  href={href}
                  style={{ color: "var(--accent-color)", cursor: shouldOpenExternally ? "pointer" : undefined }}
                  onClick={
                    shouldOpenExternally
                      ? (event) => {
                          event.preventDefault();
                          event.stopPropagation();
                          openExternalURL(href);
                        }
                      : undefined
                  }
                >
                  <MarkdownLinkContext.Provider value={true}>
                    {children}
                  </MarkdownLinkContext.Provider>
                </a>
              );
            }
            const resolvedPath = resolveMarkdownHref(currentPath, href);
            return (
              <a
                href="#"
                onClick={(e) => {
                  e.preventDefault();
                  if (resolvedPath) {
                    if (openFileLinkWithSchemeRef.current?.(resolvedPath, root)) {
                      return;
                    }
                    onFileClickRef.current?.(resolvedPath);
                  }
                }}
                style={{ color: "var(--accent-color)", cursor: "pointer" }}
                {...props}
              >
                <MarkdownLinkContext.Provider value={true}>
                  {children}
                </MarkdownLinkContext.Provider>
              </a>
            );
          },
          table: ({ node, style, ...props }: any) => (
            <div
              {...getSourceLineProps(node)}
              style={{
                width: "100%",
                overflowX: "auto",
                margin: "1.25em 0",
                border: "1px solid var(--border-color)",
                borderRadius: "10px",
                background: "rgba(0,0,0,0.02)",
              }}
            >
              <table
                {...props}
                style={{
                  width: "100%",
                  borderCollapse: "collapse",
                  fontSize: "14px",
                  lineHeight: 1.6,
                  minWidth: "520px",
                  ...style,
                }}
              />
            </div>
          ),
          thead: ({ node: _node, style, ...props }: any) => (
            <thead
              {...props}
              style={{
                background: "rgba(0,0,0,0.04)",
                ...style,
              }}
            />
          ),
          tr: ({ node: _node, style, ...props }: any) => (
            <tr
              {...props}
              style={{
                borderBottom: "1px solid var(--border-color)",
                ...style,
              }}
            />
          ),
          th: ({ node: _node, style, ...props }: any) => (
            <th
              {...props}
              style={{
                padding: "10px 12px",
                textAlign: "left",
                fontWeight: 600,
                whiteSpace: "nowrap",
                verticalAlign: "top",
                ...style,
              }}
            />
          ),
          td: ({ node: _node, style, ...props }: any) => (
            <td
              {...props}
              style={{
                padding: "10px 12px",
                verticalAlign: "top",
                borderTop: "1px solid rgba(0,0,0,0.03)",
                ...style,
              }}
            />
          ),
          blockquote: ({ node, ...props }: any) => (
            <blockquote style={{ 
              borderLeft: "3px solid var(--accent-color)", 
              margin: "1.5em 0", 
              paddingLeft: "16px", 
              color: "var(--text-secondary)",
              fontStyle: "italic",
              background: "rgba(0,0,0,0.02)",
              padding: "12px 16px",
              borderRadius: "0 8px 8px 0"
            }} {...getSourceLineProps(node)} {...props} />
          ),
          code({ className, children, ...props }: any) {
            return (
              <code
                className={className}
                style={{
                  background: "rgba(0,0,0,0.05)",
                  padding: "2px 4px",
                  borderRadius: "4px",
                  color: "inherit",
                  fontFamily: monoFontFamily,
                  fontSize: "0.9em",
                }}
                {...props}
              >
                {children}
              </code>
            );
          },
          pre: ({ node, children }: any) => {
            const codeElement = React.Children.only(children) as React.ReactElement<any>;
            const className = codeElement?.props?.className || "";
            const flattened = flattenCodeChildren(codeElement?.props?.children);
            const rawContent = flattened.text.replace(/\n$/, "");
            const searchMarks = flattened.marks
              .map((mark) => ({
                ...mark,
                end: Math.min(mark.end, rawContent.length),
              }))
              .filter((mark) => mark.start < mark.end);
            const match = /language-(\w+)/.exec(className);
            const language = match ? match[1] : "";

            if (language === "mermaid") {
              return (
                <div {...getSourceLineProps(node)}>
                  <MermaidBlock chart={rawContent} />
                </div>
              );
            }

            return (
              <MarkdownCodeBlock
                className={className}
                rawContent={rawContent}
                language={language}
                sourceLineProps={getSourceLineProps(node)}
                searchMarks={searchMarks}
              />
            );
          },
  }), [currentPath, headingsByLine, hasFileClick, handleOpenFile, root]);

  const renderedMarkdown = useMemo(() => (
    <ReactMarkdown
        // Single tildes denote ranges (21~22, 6~7); require ~~ for strikethrough.
        remarkPlugins={[
          [remarkGfm, { singleTilde: false }],
          remarkCjkFriendly,
          [remarkCjkFriendlyGfmStrikethrough, { singleTilde: false }],
          remarkMath,
          remarkRepairAutolinks,
        ]}
        remarkRehypeOptions={{ allowDangerousHtml: true }}
        rehypePlugins={[
          rehypeRaw,
          rehypeNormalizeLocalLinks,
          [rehypeSanitize, markdownSanitizeSchema],
          rehypeKatex,
          [
            rehypeHighlightSessionSearch,
            {
              query: normalizedSearchQuery,
              active: highlightActive,
              activeOccurrence: highlightActiveOccurrence,
              caseSensitive: highlightCaseSensitive,
              wholeWord: highlightWholeWord,
              regex: highlightRegex,
            },
          ],
        ]}
        urlTransform={transformMarkdownUrl}
        components={markdownComponents}
      >
        {normalizedContent}
    </ReactMarkdown>
  ), [
    markdownComponents,
    normalizedContent,
    normalizedSearchQuery,
    highlightActive,
    highlightActiveOccurrence,
    highlightCaseSensitive,
    highlightWholeWord,
    highlightRegex,
  ]);

  const viewer = (
    <div
      ref={containerRef}
      className="markdown-viewer"
      style={{
        padding: "0", // 移除内层 padding，由 FileViewer 统一控制
        color: "var(--text-primary)",
        lineHeight: 1.75,
        fontSize: "15px",
        // Long unbroken tokens (inline code identifiers, URLs, hashes) have no
        // spaces to wrap at; without a break rule they run past the message
        // column and get clipped at the phone's right edge.
        overflowWrap: "anywhere",
        wordBreak: "break-word",
      }}
    >
      {renderedMarkdown}
    </div>
  );

  if (!showOutline || outline.length === 0) return viewer;

  return (
    <div className={`markdown-document-layout${isOutlineCollapsed ? " is-outline-collapsed" : ""}${compactOutline ? " is-mobile-outline" : ""}`}>
      {compactOutline && !isOutlineCollapsed && (
        <button
          type="button"
          className="markdown-outline-backdrop"
          aria-label={t("markdown.collapseOutline")}
          onClick={() => setIsOutlineCollapsed(true)}
        />
      )}
      <aside className={`markdown-outline${isOutlineCollapsed ? " is-collapsed" : ""}`} aria-label={t("markdown.outline")}>
        <button
          type="button"
          className="markdown-outline-toggle"
          aria-label={t(isOutlineCollapsed ? "markdown.expandOutline" : "markdown.collapseOutline")}
          title={t(isOutlineCollapsed ? "markdown.expandOutline" : "markdown.collapseOutline")}
          aria-expanded={!isOutlineCollapsed}
          onClick={() => setIsOutlineCollapsed((collapsed) => !collapsed)}
        >
          {isOutlineCollapsed && (
            <svg viewBox="0 0 16 16" aria-hidden="true"><path d="m10 3-5 5 5 5" /></svg>
          )}
          <span>{t("markdown.outline")}</span>
          {!isOutlineCollapsed && (
            <svg viewBox="0 0 16 16" aria-hidden="true"><path d="m6 3 5 5-5 5" /></svg>
          )}
        </button>
        <nav>
          {outline.map((item) => (
            <button
              type="button"
              key={item.id}
              className={`markdown-outline-item${activeHeadingId === item.id ? " is-active" : ""}`}
              style={{ "--outline-level": item.level } as React.CSSProperties}
              title={item.title}
              onClick={() => {
                const heading = document.getElementById(item.id);
                const scrollContainer = scrollContainerRef?.current;
                forcedActiveHeadingRef.current = item.id;
                if (heading && scrollContainer) {
                  const nextScrollTop = scrollContainer.scrollTop
                    + heading.getBoundingClientRect().top
                    - scrollContainer.getBoundingClientRect().top
                    - 24;
                  scrollContainer.scrollTop = Math.max(0, nextScrollTop);
                } else {
                  heading?.scrollIntoView({ behavior: "auto", block: "start" });
                }
                setActiveHeadingId(item.id);
                if (compactOutline) setIsOutlineCollapsed(true);
              }}
            >
              {item.title}
            </button>
          ))}
        </nav>
      </aside>
      {viewer}
    </div>
  );
}

export const MarkdownViewer = memo(MarkdownViewerInner, (prev, next) => (
  prev.content === next.content &&
  prev.currentPath === next.currentPath &&
  prev.root === next.root &&
  Boolean(prev.onFileClick) === Boolean(next.onFileClick) &&
  prev.targetLine === next.targetLine &&
  prev.targetLineNonce === next.targetLineNonce &&
  prev.isVisible === next.isVisible &&
  prev.compactOutline === next.compactOutline &&
  prev.showOutline === next.showOutline &&
  prev.highlightQuery === next.highlightQuery &&
  Boolean(prev.highlightOptions?.caseSensitive) === Boolean(next.highlightOptions?.caseSensitive) &&
  Boolean(prev.highlightOptions?.wholeWord) === Boolean(next.highlightOptions?.wholeWord) &&
  Boolean(prev.highlightOptions?.regex) === Boolean(next.highlightOptions?.regex) &&
  Boolean(prev.highlightActive) === Boolean(next.highlightActive) &&
  prev.highlightActiveOccurrence === next.highlightActiveOccurrence
));
