import React, { memo, useEffect, useState } from "react";
import { fetchProofProtectedBlob } from "../services/file";
import { useI18n } from "../i18n";
import { ImagePreview, ImageZoomControls, useZoomableImage } from "./ImagePreview";
import "./DiagramPreview.css";

type ImageViewerProps = {
  path: string;
  root?: string;
};

function ImageViewerCanvas({ url, path }: { url: string; path: string }) {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState(false);

  useEffect(() => {
    setExpanded(false);
  }, [url, path]);

  const {
    viewportRef,
    drawingRef,
    imageRef,
    transform,
    fit,
    zoomIn,
    zoomOut,
    reset,
    viewportHandlers,
  } = useZoomableImage(url, 48);

  return (
    <div className="image-viewer">
      <div className="image-viewer-toolbar">
        <ImageZoomControls
          scale={transform.scale}
          onZoomOut={zoomOut}
          onReset={reset}
          onZoomIn={zoomIn}
          extra={
            <button
              type="button"
              title={t("diagram.expand")}
              aria-label={t("diagram.expand")}
              onClick={() => setExpanded(true)}
            >
              <svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                <path d="M8 3H3v5M16 3h5v5M21 16v5h-5M3 16v5h5" />
                <path d="m3 3 6 6m12-6-6 6m6 12-6-6M3 21l6-6" />
              </svg>
            </button>
          }
        />
      </div>
      <div
        ref={viewportRef}
        className="diagram-preview-viewport image-viewer-viewport"
        {...viewportHandlers}
      >
        <div className="diagram-preview-position" style={{ transform: `translate(${transform.x}px, ${transform.y}px) scale(${transform.scale})` }}>
          <div ref={drawingRef} className="diagram-preview-drawing">
            <img
              ref={imageRef}
              src={url}
              alt={path}
              draggable={false}
              onLoad={() => fit(false)}
              style={{
                borderRadius: "12px",
                boxShadow: "0 12px 24px rgba(31, 37, 48, 0.1)",
              }}
            />
          </div>
        </div>
      </div>
      {expanded ? (
        <ImagePreview
          src={url}
          alt={path}
          title={path.split("/").pop() || path}
          onClose={() => setExpanded(false)}
        />
      ) : null}
    </div>
  );
}

function ImageViewerInner({ path, root }: ImageViewerProps) {
  const { t } = useI18n();
  const [url, setURL] = useState("");
  const [loadState, setLoadState] = useState<"loading" | "ready" | "error">("loading");

  useEffect(() => {
    let cancelled = false;
    let objectURL = "";
    setLoadState("loading");
    setURL("");
    async function run() {
      if (!root) {
        if (!cancelled) setLoadState("error");
        return;
      }
      try {
        const blob = await fetchProofProtectedBlob({ rootId: root, path });
        if (cancelled) return;
        objectURL = URL.createObjectURL(blob);
        setURL(objectURL);
        setLoadState("ready");
      } catch {
        if (!cancelled) {
          setURL("");
          setLoadState("error");
        }
      }
    }
    void run();
    return () => {
      cancelled = true;
      if (objectURL) {
        URL.revokeObjectURL(objectURL);
      }
    };
  }, [path, root]);

  if (loadState !== "ready" || !url) {
    return (
      <div className="image-viewer image-viewer-status">
        <div style={{ color: "var(--text-secondary)" }}>
          {loadState === "error" ? t("fileViewer.previewFailed") : "Loading image..."}
        </div>
      </div>
    );
  }

  return <ImageViewerCanvas url={url} path={path} />;
}

export const ImageViewer = memo(ImageViewerInner, (prev, next) => (
  prev.path === next.path && prev.root === next.root
));
