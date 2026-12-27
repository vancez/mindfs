import assert from "node:assert/strict";
import fs from "node:fs";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { createServer } from "vite";

const webRoot = fileURLToPath(new URL("../", import.meta.url));
const readSrc = (rel) =>
  fs.readFileSync(fileURLToPath(new URL(`../src/${rel}`, import.meta.url)), "utf8");

let server;
let attachmentsMod;
let inlineTokenMod;

before(async () => {
  server = await createServer({
    root: webRoot,
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  attachmentsMod = await server.ssrLoadModule("/src/services/attachments.ts");
  inlineTokenMod = await server.ssrLoadModule("/src/components/inlineTokenModel.ts");
});

after(async () => {
  await server?.close();
});

test("isPreviewableImageFile handles MIME types, missing MIME fallback, and non-browser image formats", () => {
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "shot.png", type: "image/png" }), true);
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "photo.WEBP", type: "" }), true);
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "icon.avif", type: "application/octet-stream" }), true);
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "diagram.svg", type: "" }), true);
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "favicon.ico", type: "" }), true);

  // Formats browsers cannot decode in <img> should fall back to file chips rather than broken boxes.
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "iphone.heic", type: "image/heic" }), false);
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "scan.tiff", type: "image/tiff" }), false);
  assert.equal(attachmentsMod.isPreviewableImageFile({ name: "design.psd", type: "image/vnd.adobe.photoshop" }), false);
  assert.equal(attachmentsMod.isAnyImageFile({ name: "iphone.heic", type: "image/heic" }), true);
  assert.equal(attachmentsMod.isAnyImageFile({ name: "notes.txt", type: "text/plain" }), false);
});

test("buildPendingAttachment normalizes missing filenames and missing image MIME types", () => {
  const unnamedPng = new File(["png"], "", { type: "image/png" });
  const pngAttachment = attachmentsMod.buildPendingAttachment(unnamedPng);
  assert.equal(pngAttachment.isImage, true);
  assert.match(pngAttachment.file.name, /^pasted-image-\d+\.png$/);
  assert.ok(pngAttachment.previewUrl?.startsWith("blob:"));
  attachmentsMod.revokePendingAttachment(pngAttachment);

  const unnamedSvg = new File(["<svg/>"], "", { type: "image/svg+xml" });
  const svgUnnamedAttachment = attachmentsMod.buildPendingAttachment(unnamedSvg);
  assert.equal(svgUnnamedAttachment.isImage, true);
  assert.match(svgUnnamedAttachment.file.name, /^pasted-image-\d+\.svg$/);
  attachmentsMod.revokePendingAttachment(svgUnnamedAttachment);

  const droppedSvgNoMime = new File(["<svg xmlns='http://www.w3.org/2000/svg'/>"], "diagram.svg", { type: "" });
  const svgAttachment = attachmentsMod.buildPendingAttachment(droppedSvgNoMime);
  assert.equal(svgAttachment.isImage, true);
  assert.equal(svgAttachment.file.name, "diagram.svg");
  assert.equal(svgAttachment.file.type, "image/svg+xml");
  assert.ok(svgAttachment.previewUrl?.startsWith("blob:"));
  attachmentsMod.revokePendingAttachment(svgAttachment);

  const droppedWebpNoMime = new File(["webp"], "shot.webp", { type: "" });
  const webpAttachment = attachmentsMod.buildPendingAttachment(droppedWebpNoMime);
  assert.equal(webpAttachment.isImage, true);
  assert.equal(webpAttachment.file.type, "image/webp");
  attachmentsMod.revokePendingAttachment(webpAttachment);

  const heicAttachment = attachmentsMod.buildPendingAttachment(
    new File(["heic"], "IMG_001.heic", { type: "image/heic" }),
  );
  assert.equal(heicAttachment.isImage, false);
  assert.equal(heicAttachment.previewUrl, undefined);

  const unnamedBinary = new File(["bin"], "", { type: "application/pdf" });
  const binaryAttachment = attachmentsMod.buildPendingAttachment(unnamedBinary);
  assert.equal(binaryAttachment.isImage, false);
  assert.match(binaryAttachment.file.name, /^attachment-\d+\.pdf$/);
});

test("hasDraggedFiles distinguishes file drags from text drags", () => {
  assert.equal(attachmentsMod.hasDraggedFiles(null), false);
  assert.equal(attachmentsMod.hasDraggedFiles({ types: ["text/plain"], items: [], files: [] }), false);
  assert.equal(attachmentsMod.hasDraggedFiles({ types: ["Files"], items: [], files: [] }), true);
  assert.equal(
    attachmentsMod.hasDraggedFiles({
      types: [],
      items: [{ kind: "file" }],
      files: [],
    }),
    true,
  );
  assert.equal(
    attachmentsMod.hasDraggedFiles({
      types: [],
      items: [],
      files: [new File(["a"], "a.txt")],
    }),
    true,
  );
});

test("extractDroppedFiles handles single, multiple, fallback files, and skips directories", () => {
  const fileA = new File(["a"], "a.txt", { type: "text/plain" });
  const fileB = new File(["b"], "b.png", { type: "image/png" });
  const fakeDir = new File([""], "folder", { type: "" });

  const mixed = attachmentsMod.extractDroppedFiles({
    items: [
      { kind: "file", webkitGetAsEntry: () => ({ isDirectory: false, isFile: true }), getAsFile: () => fileA },
      { kind: "file", webkitGetAsEntry: () => ({ isDirectory: true, isFile: false }), getAsFile: () => fakeDir },
      { kind: "file", webkitGetAsEntry: () => ({ isDirectory: false, isFile: true }), getAsFile: () => fileB },
      { kind: "string", getAsFile: () => null },
    ],
    files: [fileA, fakeDir, fileB],
  });
  assert.deepEqual(mixed.files, [fileA, fileB]);
  assert.equal(mixed.skippedDirectories, 1);

  // Directory-only drop must NOT fall back to dataTransfer.files (which contains the unreadable directory entry).
  const dirOnly = attachmentsMod.extractDroppedFiles({
    items: [
      { kind: "file", webkitGetAsEntry: () => ({ isDirectory: true, isFile: false }), getAsFile: () => fakeDir },
    ],
    files: [fakeDir],
  });
  assert.deepEqual(dirOnly.files, []);
  assert.equal(dirOnly.skippedDirectories, 1);

  // Fallback when items is unavailable.
  const fallback = attachmentsMod.extractDroppedFiles({
    items: [],
    files: [fileA, fileB],
  });
  assert.deepEqual(fallback.files, [fileA, fileB]);
  assert.equal(fallback.skippedDirectories, 0);
});

test("inlineTokenModel recognizes avif and ico images alongside standard image formats", () => {
  assert.equal(inlineTokenMod.isImagePath(".mindfs/upload/2026-12-27/photo.avif"), true);
  assert.equal(inlineTokenMod.isImagePath(".mindfs/upload/2026-12-27/app.ico"), true);
  assert.equal(inlineTokenMod.isImagePath(".mindfs/upload/2026-12-27/diagram.svg"), true);
  assert.equal(inlineTokenMod.isImagePath(".mindfs/upload/2026-12-27/spec.pdf"), false);
});

test("ActionBar and task inline editor wire drag-and-drop and preview error fallback", () => {
  const actionBar = readSrc("components/ActionBar.tsx");
  const app = readSrc("App.tsx");

  assert.match(actionBar, /onDragEnter=\{handleComposerDragEnter\}/);
  assert.match(actionBar, /onDragOver=\{handleComposerDragOver\}/);
  assert.match(actionBar, /onDragLeave=\{handleComposerDragLeave\}/);
  assert.match(actionBar, /onDrop=\{handleComposerDrop\}/);
  assert.match(actionBar, /onError=\{\(\) => handleAttachmentPreviewError\(attachment\.id\)\}/);
  assert.match(actionBar, /draggable=\{false\}/);
  assert.match(actionBar, /revokePendingAttachments\(pendingAttachmentsRef\.current\)/);

  assert.match(app, /onDragEnter=\{handleTaskInlineDragEnter\}/);
  assert.match(app, /onDragOver=\{handleTaskInlineDragOver\}/);
  assert.match(app, /onDragLeave=\{handleTaskInlineDragLeave\}/);
  assert.match(app, /onDrop=\{handleTaskInlineDrop\}/);
  assert.match(app, /onError=\{\(\) => handleTaskInlineAttachmentPreviewError\(attachment\.id\)\}/);
});
