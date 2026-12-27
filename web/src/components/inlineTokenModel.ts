export type InlineTokenPart = {
  type: "text" | "file" | "skill";
  value: string;
};

export type UploadAttachment = {
  path: string;
  name: string;
  isImage: boolean;
};

const INLINE_TOKEN_PATTERN = /\[(read file|file|use skill):\s*([^\]]+)\]/g;
const UPLOAD_TOKEN_PATTERN = /\[(?:read file|file):\s*([^\]]+)\]/g;
const IMAGE_PATH_PATTERN = /\.(png|jpe?g|gif|webp|bmp|svg|avif|ico)$/i;

export function basename(path: string): string {
  const normalized = (path || "").replace(/\\/g, "/");
  const parts = normalized.split("/");
  return parts[parts.length - 1] || path;
}

export function isImagePath(path: string): boolean {
  return IMAGE_PATH_PATTERN.test(path);
}

export function parseInlineTokenParts(content: string): InlineTokenPart[] {
  const parts: InlineTokenPart[] = [];
  const pattern = new RegExp(INLINE_TOKEN_PATTERN.source, "g");
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  const text = content || "";
  while ((match = pattern.exec(text)) !== null) {
    if (match.index > lastIndex) {
      parts.push({ type: "text", value: text.slice(lastIndex, match.index) });
    }
    const kind = match[1] === "use skill" ? "skill" : "file";
    parts.push({ type: kind, value: match[2].trim() });
    lastIndex = pattern.lastIndex;
  }
  if (lastIndex < text.length) {
    parts.push({ type: "text", value: text.slice(lastIndex) });
  }
  return parts;
}

export function inlineTokenPartDisplayText(part: InlineTokenPart): string {
  if (part.type === "text") {
    return part.value;
  }
  if (part.type === "file") {
    return basename(part.value);
  }
  return part.value;
}

// Plain text exactly as InlineTokenText renders it, with a line break between
// parts so a search query (which is single-line and trimmed) can never match
// across a token boundary that the UI keeps as separate spans.
export function inlineTokenVisibleText(content: string): string {
  return parseInlineTokenParts(content)
    .map(inlineTokenPartDisplayText)
    .join("\n");
}

export function extractUploadAttachments(content: string): UploadAttachment[] {
  const attachments: UploadAttachment[] = [];
  const pattern = new RegExp(UPLOAD_TOKEN_PATTERN.source, "g");
  let match: RegExpExecArray | null;
  while ((match = pattern.exec(content || "")) !== null) {
    const path = match[1].trim();
    attachments.push({
      path,
      name: basename(path),
      isImage: isImagePath(path),
    });
  }
  return attachments;
}

export function stripImageAttachmentTokens(content: string): string {
  if (!content) {
    return "";
  }
  const pattern = new RegExp(UPLOAD_TOKEN_PATTERN.source, "g");
  const stripped = content.replace(
    pattern,
    (fullMatch, rawPath: string) => {
      const path = String(rawPath || "").trim();
      if (!isImagePath(path)) {
        return fullMatch;
      }
      return "";
    },
  );
  return stripped.replace(/\n{3,}/g, "\n\n").replace(/^[\n\s]+|[\n\s]+$/g, "");
}

export function stripUploadAttachmentTokens(content: string): string {
  if (!content) {
    return "";
  }
  const pattern = new RegExp(UPLOAD_TOKEN_PATTERN.source, "g");
  return content
    .replace(pattern, "")
    .replace(/\n{3,}/g, "\n\n")
    .replace(/^[\n\s]+|[\n\s]+$/g, "");
}
