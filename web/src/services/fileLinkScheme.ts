import { isAbsoluteFilePath, parseFileLocation } from "./fileNavigation";
import { getStoredString, removeStoredString, setStoredString } from "./storage";

export type FileLinkOpenMode = "in-page" | "scheme";

export type FileLinkSchemePreference = {
  mode: FileLinkOpenMode;
  template: string;
};

export type FileLinkSchemeVariable =
  | "projectPath"
  | "filePath"
  | "filePathWithLine"
  | "filePathWithLineCol";

export type FileLinkSchemeValidationError =
  | "empty"
  | "invalidScheme"
  | "disallowedScheme";

export const FILE_LINK_SCHEME_STORAGE_KEY = "mindfs-file-link-scheme";

export const DEFAULT_FILE_LINK_SCHEME_PREFERENCE: FileLinkSchemePreference = {
  mode: "in-page",
  template: "",
};

export const FILE_LINK_SCHEME_VARIABLES: readonly FileLinkSchemeVariable[] = [
  "projectPath",
  "filePath",
  "filePathWithLine",
  "filePathWithLineCol",
] as const;

const VALID_SCHEME_PREFIX_RE = /^[a-zA-Z][a-zA-Z0-9+.-]*:/;
const DISALLOWED_SCHEME_RE = /^(javascript|vbscript|data|blob|about):/i;
const WINDOWS_DRIVE_RE = /^([A-Za-z]:)(?:\/(.*))?$/;
const LEADING_SLASH_WINDOWS_DRIVE_RE = /^\/([A-Za-z]:(?:\/|$))/;
const PLACEHOLDER_RE = /\{(projectPath|filePath|filePathWithLine|filePathWithLineCol)\}/g;

function safeDecodeURIComponent(input: string): string {
  try {
    return decodeURIComponent(input);
  } catch {
    return input;
  }
}

function normalizeAbsoluteOrRelativeSegments(pathPart: string, isAbsolute: boolean): string {
  const parts = pathPart.split("/").filter((part) => part && part !== ".");
  const normalized: string[] = [];
  for (const part of parts) {
    if (part === "..") {
      if (normalized.length > 0 && normalized[normalized.length - 1] !== "..") {
        normalized.pop();
      } else if (!isAbsolute) {
        normalized.push("..");
      }
      continue;
    }
    normalized.push(part);
  }
  return normalized.join("/");
}

export function normalizeFullPath(input?: string | null): string {
  let raw = String(input || "").trim();
  if (!raw) return "";

  if (/^file:\/\//i.test(raw)) {
    raw = raw.slice("file://".length);
    if (/^localhost\//i.test(raw)) {
      raw = raw.slice("localhost".length);
    }
    raw = safeDecodeURIComponent(raw);
  }

  let normalized = raw.replace(/\\/g, "/");
  if (LEADING_SLASH_WINDOWS_DRIVE_RE.test(normalized)) {
    normalized = normalized.slice(1);
  }

  const driveMatch = WINDOWS_DRIVE_RE.exec(normalized);
  if (driveMatch) {
    const drive = driveMatch[1];
    const rest = normalizeAbsoluteOrRelativeSegments(driveMatch[2] || "", true);
    return rest ? `${drive}/${rest}` : `${drive}/`;
  }

  if (normalized.startsWith("/")) {
    const rest = normalizeAbsoluteOrRelativeSegments(normalized.slice(1), true);
    return rest ? `/${rest}` : "/";
  }

  return normalizeAbsoluteOrRelativeSegments(normalized, false);
}

export function resolveFullFilePath(targetPath: string, rootPath?: string | null): string {
  const normalizedTarget = normalizeFullPath(targetPath);
  const normalizedRoot = normalizeFullPath(rootPath);

  if (!normalizedTarget) {
    return normalizedRoot;
  }

  if (isAbsoluteFilePath(normalizedTarget)) {
    return normalizedTarget;
  }

  if (!normalizedRoot) {
    return normalizedTarget;
  }

  const base = normalizedRoot.endsWith("/")
    ? normalizedRoot.slice(0, -1)
    : normalizedRoot;
  return normalizeFullPath(`${base}/${normalizedTarget}`);
}

export function validateFileLinkSchemeTemplate(
  template: string,
): FileLinkSchemeValidationError | null {
  const trimmed = String(template || "").trim();
  if (!trimmed) {
    return "empty";
  }
  if (!VALID_SCHEME_PREFIX_RE.test(trimmed)) {
    return "invalidScheme";
  }
  if (DISALLOWED_SCHEME_RE.test(trimmed)) {
    return "disallowedScheme";
  }
  return null;
}

export function normalizeFileLinkSchemePreference(
  value: unknown,
): FileLinkSchemePreference {
  if (!value || typeof value !== "object") {
    return DEFAULT_FILE_LINK_SCHEME_PREFERENCE;
  }
  const input = value as Partial<FileLinkSchemePreference>;
  const template = typeof input.template === "string" ? input.template.trim() : "";
  const mode: FileLinkOpenMode =
    input.mode === "scheme" && !validateFileLinkSchemeTemplate(template)
      ? "scheme"
      : "in-page";
  return { mode, template };
}

export function loadFileLinkSchemePreference(): FileLinkSchemePreference {
  const raw = getStoredString(FILE_LINK_SCHEME_STORAGE_KEY);
  if (!raw) {
    return DEFAULT_FILE_LINK_SCHEME_PREFERENCE;
  }
  try {
    return normalizeFileLinkSchemePreference(JSON.parse(raw));
  } catch {
    return DEFAULT_FILE_LINK_SCHEME_PREFERENCE;
  }
}

export function persistFileLinkSchemePreference(
  preference: FileLinkSchemePreference,
): void {
  const normalized = normalizeFileLinkSchemePreference(preference);
  if (normalized.mode === "in-page" && !normalized.template) {
    removeStoredString(FILE_LINK_SCHEME_STORAGE_KEY);
    return;
  }
  setStoredString(FILE_LINK_SCHEME_STORAGE_KEY, JSON.stringify(normalized));
}

function encodeSchemePlaceholderValue(value: string, inQuery: boolean): string {
  let encoded = value
    .replace(/%/g, "%25")
    .replace(/#/g, "%23")
    .replace(/\?/g, "%3F")
    .replace(/\s/g, (char) => encodeURIComponent(char));
  if (inQuery) {
    encoded = encoded
      .replace(/&/g, "%26")
      .replace(/=/g, "%3D")
      .replace(/\+/g, "%2B");
  }
  return encoded;
}

export function buildFileLinkSchemeURL(
  template: string,
  input: {
    targetPath: string;
    rootPath?: string | null;
  },
): string | null {
  const trimmedTemplate = String(template || "").trim();
  if (validateFileLinkSchemeTemplate(trimmedTemplate)) {
    return null;
  }

  let rawTarget = String(input.targetPath || "").trim();
  if (!rawTarget) {
    return null;
  }
  if (/^file:\/\//i.test(rawTarget)) {
    rawTarget = rawTarget.slice("file://".length);
    if (/^localhost\//i.test(rawTarget)) {
      rawTarget = rawTarget.slice("localhost".length);
    }
    const hashIndex = rawTarget.indexOf("#");
    if (hashIndex >= 0) {
      rawTarget = `${safeDecodeURIComponent(rawTarget.slice(0, hashIndex))}${safeDecodeURIComponent(rawTarget.slice(hashIndex))}`;
    } else {
      rawTarget = safeDecodeURIComponent(rawTarget);
    }
  }

  const parsed = parseFileLocation(rawTarget);
  const projectPath = normalizeFullPath(input.rootPath);
  const filePath = resolveFullFilePath(parsed.path, projectPath);
  if (!filePath) {
    return null;
  }

  const line = parsed.targetLine && parsed.targetLine > 0 ? parsed.targetLine : 1;
  const column = parsed.targetColumn && parsed.targetColumn > 0 ? parsed.targetColumn : 1;
  const values: Record<FileLinkSchemeVariable, string> = {
    projectPath,
    filePath,
    filePathWithLine: `${filePath}:${line}`,
    filePathWithLineCol: `${filePath}:${line}:${column}`,
  };

  const queryIndex = trimmedTemplate.indexOf("?");
  const hashIndex = trimmedTemplate.indexOf("#");

  const result = trimmedTemplate.replace(
    PLACEHOLDER_RE,
    (_match, key: FileLinkSchemeVariable, offset: number) => {
      const inHash = hashIndex >= 0 && offset > hashIndex;
      const inQuery = queryIndex >= 0 && offset > queryIndex && !inHash;
      let replacement = values[key] ?? "";
      // Collapse a single duplicate leading slash for POSIX paths inside
      // authority-based path templates (e.g. `vscode://file/{filePath}` ->
      // `vscode://file/Users/...` instead of `vscode://file//Users/...`),
      // while preserving `://` and query parameters (`?file=/Users/...`).
      if (
        !inQuery &&
        !inHash &&
        replacement.startsWith("/") &&
        offset > 0 &&
        trimmedTemplate[offset - 1] === "/" &&
        !trimmedTemplate.slice(0, offset).endsWith("://")
      ) {
        replacement = replacement.slice(1);
      }
      return encodeSchemePlaceholderValue(replacement, inQuery);
    },
  );

  if (validateFileLinkSchemeTemplate(result)) {
    return null;
  }
  return result;
}
