import { defaultUrlTransform } from "react-markdown";

type HastNode = {
  type: string;
  tagName?: string;
  properties?: Record<string, unknown>;
  children?: HastNode[];
};

const EXTERNAL_HREF_RE = /^(https?:|mailto:|tel:)/i;
const SAFE_DATA_IMAGE_URL_RE = /^data:image\/[a-z0-9.+-]+(?:;[a-z0-9=+-]+)*,/i;
const DISALLOWED_SCHEME_RE = /^(javascript|vbscript|data|blob|about|irc|ircs|xmpp):/i;
const WINDOWS_DRIVE_RE = /^[A-Za-z]:(?:[\\/]|$)/;
const ENCODED_BACKSLASH_RE = /%5c/gi;
const LEADING_SLASH_WINDOWS_DRIVE_RE = /^\/([A-Za-z]:(?:[\\/]|$))/;
const TOP_LEVEL_FILE_LINE_RE = /^([^/:?#\s]+):(\d+)(?::\d+)?(?:-\d+(?::\d+)?)?$/;
const COMMON_EXTENSIONLESS_FILENAMES = new Set([
  "brewfile",
  "caddyfile",
  "changelog",
  "dockerfile",
  "fastfile",
  "gemfile",
  "jenkinsfile",
  "justfile",
  "license",
  "makefile",
  "podfile",
  "procfile",
  "rakefile",
  "readme",
  "vagrantfile",
]);

function safeDecodeURIComponent(input: string): string {
  try {
    return decodeURIComponent(input);
  } catch {
    return input;
  }
}

function splitHash(input: string): [string, string] {
  const hashIndex = input.indexOf("#");
  if (hashIndex < 0) return [input, ""];
  return [input.slice(0, hashIndex), input.slice(hashIndex)];
}

export function isExternalHref(href: string): boolean {
  return EXTERNAL_HREF_RE.test(href.trim());
}

function normalizePosixPath(input: string): string {
  const absolute = input.startsWith("/");
  const parts = input.split("/").filter((part) => part && part !== ".");
  const normalized: string[] = [];
  for (const part of parts) {
    if (part === "..") {
      normalized.pop();
      continue;
    }
    normalized.push(part);
  }
  return absolute ? `/${normalized.join("/")}` : normalized.join("/");
}

function dirnamePosix(input: string): string {
  const normalized = normalizePosixPath(input.replace(/\\/g, "/"));
  if (!normalized || !normalized.includes("/")) return ".";
  const parts = normalized.split("/");
  parts.pop();
  return parts.join("/") || ".";
}

function stripLeadingSlashBeforeWindowsDrive(input: string): string {
  return LEADING_SLASH_WINDOWS_DRIVE_RE.test(input) ? input.slice(1) : input;
}

/**
 * Normalize local file hrefs before `rehype-sanitize` and `react-markdown`'s
 * URL filter run, so Windows drive paths (`D:/...`, `C:\...`), `file://` URLs,
 * and top-level `file:line` references (`README.md:10`) are not misclassified
 * as unknown URI schemes and stripped to `href=""`.
 *
 * External and unsafe schemes (`javascript:`, `vbscript:`, `data:`, etc.) are
 * returned unchanged so the downstream sanitizer handles them strictly.
 */
export function normalizeLocalHrefForSanitize(rawHref: string): string {
  const trimmed = rawHref.trim();
  if (!trimmed || trimmed.startsWith("#") || trimmed.startsWith("/")) {
    return rawHref;
  }
  if (isExternalHref(trimmed) || DISALLOWED_SCHEME_RE.test(trimmed)) {
    return rawHref;
  }

  if (/^file:\/\//i.test(trimmed)) {
    return `file://${trimmed.slice("file://".length)}`;
  }
  if (/^file:\/(?!\/)/i.test(trimmed)) {
    return `file:///${trimmed.slice("file:/".length)}`;
  }

  const [pathPart, hashPart] = splitHash(trimmed);
  const pathWithDecodedBackslashes = pathPart.replace(ENCODED_BACKSLASH_RE, "\\");
  if (WINDOWS_DRIVE_RE.test(pathWithDecodedBackslashes)) {
    return `file:///${pathWithDecodedBackslashes.replace(/\\/g, "/")}${hashPart}`;
  }

  const normalizedSlashes = pathWithDecodedBackslashes.includes("\\")
    ? pathWithDecodedBackslashes.replace(/\\/g, "/")
    : pathWithDecodedBackslashes;

  if (!normalizedSlashes.includes("/")) {
    const match = TOP_LEVEL_FILE_LINE_RE.exec(normalizedSlashes);
    if (match) {
      const fileName = match[1];
      if (
        fileName.includes(".") ||
        COMMON_EXTENSIONLESS_FILENAMES.has(fileName.toLowerCase())
      ) {
        return `./${normalizedSlashes}${hashPart}`;
      }
    }
  }

  if (normalizedSlashes !== pathPart) {
    return `${normalizedSlashes}${hashPart}`;
  }

  return rawHref;
}

function visitHast(node: HastNode) {
  if (node.type === "element" && node.properties) {
    if (node.tagName === "a" && typeof node.properties.href === "string") {
      node.properties.href = normalizeLocalHrefForSanitize(node.properties.href);
    } else if (node.tagName === "img" && typeof node.properties.src === "string") {
      node.properties.src = normalizeLocalHrefForSanitize(node.properties.src);
    }
  }
  if (Array.isArray(node.children)) {
    for (const child of node.children) {
      visitHast(child);
    }
  }
}

export function rehypeNormalizeLocalLinks() {
  return (tree: HastNode) => {
    visitHast(tree);
  };
}

export function isSafeDataImageUrl(url: string): boolean {
  return SAFE_DATA_IMAGE_URL_RE.test(url.trim());
}

export function transformMarkdownUrl(url: string, key: string): string {
  if ((key === "href" || key === "src") && /^file:\/\//i.test(url)) {
    return url;
  }
  if (key === "src" && (isSafeDataImageUrl(url) || /^blob:/i.test(url.trim()))) {
    return url;
  }
  return defaultUrlTransform(url);
}

export function resolveMarkdownHref(currentPath: string, href: string): string {
  const trimmed = href.trim();
  if (!trimmed) return "";

  if (/^file:\/\//i.test(trimmed)) {
    let raw = trimmed.slice("file://".length);
    if (/^localhost\//i.test(raw)) {
      raw = raw.slice("localhost".length);
    }
    const [pathPart, hashPart] = splitHash(raw);
    const decodedPath = stripLeadingSlashBeforeWindowsDrive(
      safeDecodeURIComponent(pathPart).replace(/\\/g, "/"),
    );
    return `${decodedPath}${safeDecodeURIComponent(hashPart)}`;
  }

  const [pathPart, hashPart] = splitHash(trimmed);
  const decodedPath = safeDecodeURIComponent(pathPart).replace(/\\/g, "/");
  const decodedHash = safeDecodeURIComponent(hashPart);

  if (WINDOWS_DRIVE_RE.test(decodedPath)) {
    return `${decodedPath}${decodedHash}`;
  }

  if (decodedPath.startsWith("/")) {
    return `${stripLeadingSlashBeforeWindowsDrive(decodedPath)}${decodedHash}`;
  }

  const baseDir = currentPath ? dirnamePosix(currentPath) : ".";
  return `${normalizePosixPath(`${baseDir}/${decodedPath}`)}${decodedHash}`;
}
