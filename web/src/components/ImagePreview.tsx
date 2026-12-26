import React, { useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../i18n";
import { ExitIcon } from "./ExitIcon";
import { diagramGesture, zoomDiagramAt, type DiagramPoint, type DiagramTransform } from "./diagramZoom";
import "./DiagramPreview.css";

export function ImageZoomControls({
  scale,
  onZoomOut,
  onReset,
  onZoomIn,
  extra,
}: {
  scale: number;
  onZoomOut: () => void;
  onReset: () => void;
  onZoomIn: () => void;
  extra?: React.ReactNode;
}) {
  const { t } = useI18n();
  return (
    <div className="diagram-preview-controls">
      <button type="button" title={t("diagram.zoomOut")} aria-label={t("diagram.zoomOut")} disabled={scale <= 0.25} onClick={onZoomOut}>
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
          <circle cx="10.5" cy="10.5" r="7.5" /><path d="m16 16 5 5M7 10.5h7" />
        </svg>
      </button>
      <button type="button" title={t("diagram.reset")} aria-label={t("diagram.reset")} onClick={onReset}>{Math.round(scale * 100)}%</button>
      <button type="button" title={t("diagram.zoomIn")} aria-label={t("diagram.zoomIn")} disabled={scale >= 16} onClick={onZoomIn}>
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
          <circle cx="10.5" cy="10.5" r="7.5" /><path d="m16 16 5 5M7 10.5h7M10.5 7v7" />
        </svg>
      </button>
      {extra}
    </div>
  );
}

export function useZoomableImage(src: string, padding = 32) {
  const viewportRef = useRef<HTMLDivElement>(null);
  const drawingRef = useRef<HTMLDivElement>(null);
  const imageRef = useRef<HTMLImageElement>(null);
  const pointsRef = useRef(new Map<number, DiagramPoint>());
  const lastFitKeyRef = useRef("");
  const [transform, setTransform] = useState<DiagramTransform>({ x: 0, y: 0, scale: 1 });

  const fit = useCallback((force = false) => {
    const element = imageRef.current;
    const surface = viewportRef.current;
    const container = drawingRef.current;
    if (!element || !surface || !container) return;
    if (surface.clientWidth <= 0 || surface.clientHeight <= 0) return;
    const width = element.naturalWidth || element.getBoundingClientRect().width || 800;
    const height = element.naturalHeight || element.getBoundingClientRect().height || 600;
    const availW = Math.max(1, surface.clientWidth - padding);
    const availH = Math.max(1, surface.clientHeight - padding);
    const fitKey = `${src}:${availW}x${availH}:${width}x${height}`;
    if (!force && lastFitKeyRef.current === fitKey) return;
    lastFitKeyRef.current = fitKey;
    const scale = Math.min(1, availW / width, availH / height);
    const fittedWidth = Math.max(1, width * scale);
    const fittedHeight = Math.max(1, height * scale);
    element.style.width = `${fittedWidth}px`;
    element.style.height = `${fittedHeight}px`;
    element.style.maxWidth = "none";
    container.style.width = `${fittedWidth}px`;
    container.style.height = `${fittedHeight}px`;
    pointsRef.current.clear();
    setTransform({ x: 0, y: 0, scale: 1 });
  }, [padding, src]);

  useEffect(() => {
    lastFitKeyRef.current = "";
    const surface = viewportRef.current;
    if (!surface) return;
    const observer = new ResizeObserver(() => fit(false));
    observer.observe(surface);
    fit(true);
    return () => observer.disconnect();
  }, [fit, src]);

  const localPoint = useCallback((event: { clientX: number; clientY: number }): DiagramPoint => {
    const rect = viewportRef.current!.getBoundingClientRect();
    return { x: event.clientX - rect.left - rect.width / 2, y: event.clientY - rect.top - rect.height / 2 };
  }, []);

  useEffect(() => {
    const surface = viewportRef.current;
    if (!surface) return;
    const wheel = (event: WheelEvent) => {
      event.preventDefault();
      const factor = Math.exp(-Math.max(-100, Math.min(100, event.deltaY)) * 0.01);
      setTransform(current => zoomDiagramAt(current, factor, localPoint(event)));
    };
    surface.addEventListener("wheel", wheel, { passive: false });
    return () => surface.removeEventListener("wheel", wheel);
  }, [localPoint, src]);

  const zoom = useCallback((factor: number) => {
    setTransform(current => zoomDiagramAt(current, factor, { x: 0, y: 0 }));
  }, []);

  const reset = useCallback(() => {
    setTransform({ x: 0, y: 0, scale: 1 });
  }, []);

  const release = useCallback((event: React.PointerEvent) => {
    pointsRef.current.delete(event.pointerId);
  }, []);

  const viewportHandlers = {
    onPointerDown: (event: React.PointerEvent<HTMLDivElement>) => {
      if (event.pointerType === "mouse" && event.button !== 0) return;
      event.currentTarget.setPointerCapture(event.pointerId);
      pointsRef.current.set(event.pointerId, localPoint(event));
    },
    onPointerMove: (event: React.PointerEvent<HTMLDivElement>) => {
      if (!pointsRef.current.has(event.pointerId)) return;
      const before = diagramGesture([...pointsRef.current.values()]);
      pointsRef.current.set(event.pointerId, localPoint(event));
      const after = diagramGesture([...pointsRef.current.values()]);
      const factor = before.distance > 0 && after.distance > 0 ? after.distance / before.distance : 1;
      setTransform(current => zoomDiagramAt(current, factor, before.center, after.center));
    },
    onPointerUp: release,
    onPointerCancel: release,
    onLostPointerCapture: release,
    onDoubleClick: (event: React.MouseEvent<HTMLDivElement>) => {
      const anchor = localPoint(event);
      setTransform(current => current.scale > 1 ? { x: 0, y: 0, scale: 1 } : zoomDiagramAt(current, 2, anchor));
    },
  };

  return {
    viewportRef,
    drawingRef,
    imageRef,
    transform,
    fit,
    zoomIn: () => zoom(1.5),
    zoomOut: () => zoom(1 / 1.5),
    reset,
    viewportHandlers,
  };
}

export function ImagePreview({
  src,
  alt = "",
  title,
  onClose,
}: {
  src: string;
  alt?: string;
  title?: string;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const dialog = useRef<HTMLDialogElement>(null);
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
  } = useZoomableImage(src);

  useEffect(() => {
    const node = dialog.current;
    if (!node) return;
    const previousFocus = document.activeElement;
    node.showModal();
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      node.close();
      document.body.style.overflow = overflow;
      if (previousFocus instanceof HTMLElement) previousFocus.focus();
    };
  }, []);

  const heading = title || alt || t("image.preview");

  return createPortal(
    <dialog
      ref={dialog}
      className="diagram-preview"
      aria-label={heading}
      onCancel={event => {
        event.preventDefault();
        onClose();
      }}
    >
      <div className="diagram-preview-toolbar">
        <strong>{heading}</strong>
        <ImageZoomControls
          scale={transform.scale}
          onZoomOut={zoomOut}
          onReset={reset}
          onZoomIn={zoomIn}
          extra={
            <button type="button" title={t("common.close")} aria-label={t("common.close")} onClick={onClose} autoFocus>
              <ExitIcon />
            </button>
          }
        />
      </div>
      <div
        ref={viewportRef}
        className="diagram-preview-viewport"
        {...viewportHandlers}
      >
        <div className="diagram-preview-position" style={{ transform: `translate(${transform.x}px, ${transform.y}px) scale(${transform.scale})` }}>
          <div ref={drawingRef} className="diagram-preview-drawing">
            <img ref={imageRef} src={src} alt={alt} draggable={false} onLoad={() => fit(false)} />
          </div>
        </div>
      </div>
      <div className="diagram-preview-hint">{t("diagram.gestures")}</div>
    </dialog>,
    document.body,
  );
}
