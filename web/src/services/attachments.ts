export type PendingAttachment = {
  id: string;
  file: File;
  previewUrl?: string;
  isImage: boolean;
};

const PREVIEWABLE_IMAGE_EXTENSIONS = new Set([
  ".png",
  ".jpg",
  ".jpeg",
  ".gif",
  ".webp",
  ".bmp",
  ".svg",
  ".ico",
  ".avif",
]);

const NON_PREVIEWABLE_IMAGE_EXTENSIONS = new Set([
  ".heic",
  ".heif",
  ".tif",
  ".tiff",
  ".psd",
  ".raw",
  ".cr2",
  ".nef",
  ".arw",
  ".dng",
  ".xcf",
]);

const NON_PREVIEWABLE_IMAGE_MIMES = new Set([
  "image/heic",
  "image/heif",
  "image/heic-sequence",
  "image/heif-sequence",
  "image/tiff",
  "image/x-tiff",
  "image/vnd.adobe.photoshop",
  "image/x-photoshop",
  "image/x-xcf",
  "image/x-canon-cr2",
  "image/x-nikon-nef",
  "image/x-sony-arw",
  "image/x-adobe-dng",
]);

const IMAGE_EXTENSION_TO_MIME: Record<string, string> = {
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
  ".bmp": "image/bmp",
  ".svg": "image/svg+xml",
  ".ico": "image/x-icon",
  ".avif": "image/avif",
};

const MIME_SUBTYPE_TO_EXT: Record<string, string> = {
  jpeg: "jpg",
  "svg+xml": "svg",
  "x-icon": "ico",
  "vnd.microsoft.icon": "ico",
  "x-ms-bmp": "bmp",
  "vnd.adobe.photoshop": "psd",
  "x-photoshop": "psd",
};

type FileLike = Pick<File, "name" | "type">;

type DataTransferItemWithEntry = DataTransferItem & {
  webkitGetAsEntry?: () => { isDirectory?: boolean; isFile?: boolean } | null;
};

export type DroppedFilesResult = {
  files: File[];
  skippedDirectories: number;
};

export function getFileExtension(name?: string | null): string {
  const trimmed = String(name || "").trim();
  const base = trimmed.split(/[\\/]/).pop() || "";
  const dot = base.lastIndexOf(".");
  if (dot <= 0 || dot === base.length - 1) {
    return "";
  }
  return base.slice(dot).toLowerCase();
}

function normalizedMimeType(mime?: string | null): string {
  return String(mime || "").split(";")[0].trim().toLowerCase();
}

export function isAnyImageFile(file: FileLike): boolean {
  const mime = normalizedMimeType(file.type);
  if (mime.startsWith("image/")) {
    return true;
  }
  const ext = getFileExtension(file.name);
  return PREVIEWABLE_IMAGE_EXTENSIONS.has(ext) || NON_PREVIEWABLE_IMAGE_EXTENSIONS.has(ext);
}

export function isPreviewableImageFile(file: FileLike): boolean {
  const mime = normalizedMimeType(file.type);
  const ext = getFileExtension(file.name);
  if (NON_PREVIEWABLE_IMAGE_MIMES.has(mime) || NON_PREVIEWABLE_IMAGE_EXTENSIONS.has(ext)) {
    return false;
  }
  if (mime.startsWith("image/")) {
    return true;
  }
  return PREVIEWABLE_IMAGE_EXTENSIONS.has(ext);
}

function inferExtensionFromMime(mime: string, fallbackForImage: boolean): string {
  const slash = mime.indexOf("/");
  if (slash <= 0 || slash === mime.length - 1) {
    return fallbackForImage ? "png" : "";
  }
  const subtype = mime.slice(slash + 1);
  if (MIME_SUBTYPE_TO_EXT[subtype]) {
    return MIME_SUBTYPE_TO_EXT[subtype];
  }
  const clean = subtype.replace(/\+.*$/, "").replace(/^x-/, "").replace(/[^a-z0-9]/g, "");
  if (clean) {
    return clean;
  }
  return fallbackForImage ? "png" : "";
}

function createAttachmentPreviewUrl(file: File): string | undefined {
  if (typeof URL === "undefined" || typeof URL.createObjectURL !== "function") {
    return undefined;
  }
  // Browsers refuse to render blob: URLs for SVG unless the Blob carries image/svg+xml.
  const ext = getFileExtension(file.name);
  const mime = normalizedMimeType(file.type);
  if (ext === ".svg" && mime !== "image/svg+xml") {
    return URL.createObjectURL(new Blob([file], { type: "image/svg+xml" }));
  }
  return URL.createObjectURL(file);
}

export function buildPendingAttachment(file: File): PendingAttachment {
  const mime = normalizedMimeType(file.type);
  const ext = getFileExtension(file.name);
  const isAnyImage = isAnyImageFile(file);
  const isImage = isPreviewableImageFile(file);
  const inferredMime = !mime || mime === "application/octet-stream"
    ? IMAGE_EXTENSION_TO_MIME[ext] || mime
    : mime;

  let normalizedFile = file;
  if (!file.name) {
    const fallbackExt = inferExtensionFromMime(inferredMime, isAnyImage);
    const stem = isAnyImage ? `pasted-image-${Date.now()}` : `attachment-${Date.now()}`;
    const fileName = fallbackExt ? `${stem}.${fallbackExt}` : stem;
    normalizedFile = new File([file], fileName, {
      type: inferredMime || (isAnyImage ? "image/png" : "application/octet-stream"),
      lastModified: file.lastModified || Date.now(),
    });
  } else if (inferredMime && inferredMime !== mime) {
    normalizedFile = new File([file], file.name, {
      type: inferredMime,
      lastModified: file.lastModified || Date.now(),
    });
  }

  return {
    id: `${normalizedFile.name}-${normalizedFile.size}-${normalizedFile.lastModified}-${Math.random().toString(36).slice(2, 8)}`,
    file: normalizedFile,
    isImage,
    previewUrl: isImage ? createAttachmentPreviewUrl(normalizedFile) : undefined,
  };
}

export function revokePendingAttachment(attachment: Pick<PendingAttachment, "previewUrl"> | null | undefined): void {
  if (attachment?.previewUrl && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
    URL.revokeObjectURL(attachment.previewUrl);
  }
}

export function revokePendingAttachments(attachments: ReadonlyArray<Pick<PendingAttachment, "previewUrl">>): void {
  attachments.forEach((attachment) => revokePendingAttachment(attachment));
}

export function hasDraggedFiles(dataTransfer: DataTransfer | null | undefined): boolean {
  if (!dataTransfer) {
    return false;
  }
  const types = Array.from(dataTransfer.types || []);
  if (types.includes("Files")) {
    return true;
  }
  const items = Array.from(dataTransfer.items || []);
  if (items.some((item) => item.kind === "file")) {
    return true;
  }
  return (dataTransfer.files?.length || 0) > 0;
}

export function extractDroppedFiles(dataTransfer: DataTransfer | null | undefined): DroppedFilesResult {
  if (!dataTransfer) {
    return { files: [], skippedDirectories: 0 };
  }
  const items = Array.from(dataTransfer.items || []) as DataTransferItemWithEntry[];
  if (items.length > 0) {
    const files: File[] = [];
    let skippedDirectories = 0;
    for (const item of items) {
      if (item.kind !== "file") {
        continue;
      }
      const entry = typeof item.webkitGetAsEntry === "function" ? item.webkitGetAsEntry() : null;
      if (entry?.isDirectory) {
        skippedDirectories += 1;
        continue;
      }
      const file = item.getAsFile();
      if (file) {
        files.push(file);
      }
    }
    if (files.length > 0 || skippedDirectories > 0) {
      return { files, skippedDirectories };
    }
  }
  return {
    files: Array.from(dataTransfer.files || []),
    skippedDirectories: 0,
  };
}

export function extractClipboardImageFiles(clipboardData: DataTransfer | null | undefined): File[] {
  if (!clipboardData) {
    return [];
  }
  const items = Array.from(clipboardData.items || []);
  if (items.length > 0) {
    const files = items
      .filter((item) => item.kind === "file")
      .map((item) => item.getAsFile())
      .filter((file): file is File => !!file && isAnyImageFile(file));
    if (files.length > 0) {
      return files;
    }
  }
  return Array.from(clipboardData.files || []).filter((file) => isAnyImageFile(file));
}
