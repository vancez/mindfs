import React, { useState, useEffect, useCallback } from "react";
import { errorService, type AppError } from "../services/error";
import { useI18n } from "../i18n";

type ToastItem = {
  id: string;
  error: AppError;
  expiresAt: number;
};

export function ToastContainer(): React.ReactElement {
  const [toasts, setToasts] = useState<ToastItem[]>([]);

  // Subscribe to errors
  useEffect(() => {
    const unsubscribe = errorService.subscribe((error) => {
      // Only show non-fatal errors as toasts
      if (error.severity === "fatal") return;

      const id = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
      const duration = error.severity === "error" ? 5000 : 3000;

      setToasts((prev) => [
        ...prev,
        {
          id,
          error,
          expiresAt: Date.now() + duration,
        },
      ]);
    });

    return unsubscribe;
  }, []);

  // Auto-remove expired toasts
  useEffect(() => {
    if (toasts.length === 0) return;

    const timer = setInterval(() => {
      const now = Date.now();
      setToasts((prev) => prev.filter((t) => t.expiresAt > now));
    }, 500);

    return () => clearInterval(timer);
  }, [toasts.length]);

  const removeToast = useCallback((id: string) => {
    setToasts((prev) => prev.filter((t) => t.id !== id));
  }, []);

  const handleRetry = useCallback(async (toast: ToastItem) => {
    if (toast.error.retryAction) {
      removeToast(toast.id);
      try {
        await toast.error.retryAction();
      } catch (e) {
        console.error("Retry failed:", e);
      }
    }
  }, [removeToast]);

  if (toasts.length === 0) return <></>;

  return (
    <div
      style={{
        position: "fixed",
        bottom: "calc(74px + var(--mindfs-safe-area-bottom, 0px))",
        left: "50%",
        transform: "translateX(-50%)",
        display: "flex",
        flexDirection: "column",
        gap: "8px",
        zIndex: 10200,
        maxWidth: "520px",
        width: "100%",
        padding: "0 16px",
        boxSizing: "border-box",
        pointerEvents: "none",
      }}
    >
      {toasts.map((toast) => (
        <Toast
          key={toast.id}
          error={toast.error}
          onClose={() => removeToast(toast.id)}
          onRetry={toast.error.recoverable ? () => handleRetry(toast) : undefined}
        />
      ))}
    </div>
  );
}

type ToastProps = {
  error: AppError;
  onClose: () => void;
  onRetry?: () => void;
};

function Toast({ error, onClose, onRetry }: ToastProps): React.ReactElement {
  const { t } = useI18n();
  const tone =
    error.severity === "error"
      ? { bg: "rgba(185, 28, 28, 0.94)", border: "rgba(252, 165, 165, 0.28)" }
      : error.severity === "warning"
      ? { bg: "rgba(180, 83, 9, 0.94)", border: "rgba(253, 224, 71, 0.28)" }
      : { bg: "rgba(23, 37, 84, 0.94)", border: "rgba(147, 197, 253, 0.28)" };

  const message = error.usesDefaultMessage && error.messageKey ? t(error.messageKey) : error.message;

  return (
    <div
      role="status"
      style={{
        display: "flex",
        alignItems: "center",
        gap: "10px",
        padding: "11px 14px",
        background: tone.bg,
        border: `1px solid ${tone.border}`,
        backdropFilter: "saturate(180%) blur(16px)",
        WebkitBackdropFilter: "saturate(180%) blur(16px)",
        borderRadius: "14px",
        boxShadow: "0 8px 28px rgba(15, 23, 42, 0.26)",
        color: "#fff",
        animation: "toastSlideIn 200ms cubic-bezier(0.22, 1, 0.36, 1)",
        pointerEvents: "auto",
      }}
    >
      <style>
        {`
          @keyframes toastSlideIn {
            from {
              opacity: 0;
              transform: translateY(12px) scale(0.98);
            }
            to {
              opacity: 1;
              transform: translateY(0) scale(1);
            }
          }
        `}
      </style>

      {/* Icon */}
      <span aria-hidden="true" style={{ display: "inline-flex", alignItems: "center", justifyContent: "center", flexShrink: 0, opacity: 0.95 }}>
        {error.severity === "error" ? (
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round">
            <circle cx="12" cy="12" r="9" />
            <path d="m15 9-6 6" />
            <path d="m9 9 6 6" />
          </svg>
        ) : error.severity === "warning" ? (
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round">
            <path d="m10.29 3.86-8.47 14.6A2 2 0 0 0 3.55 21h16.9a2 2 0 0 0 1.73-2.54l-8.47-14.6a2 2 0 0 0-3.42 0Z" />
            <line x1="12" y1="9" x2="12" y2="13" />
            <line x1="12" y1="17" x2="12.01" y2="17" />
          </svg>
        ) : (
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round">
            <circle cx="12" cy="12" r="9" />
            <line x1="12" y1="16" x2="12" y2="12" />
            <line x1="12" y1="8" x2="12.01" y2="8" />
          </svg>
        )}
      </span>

      {/* Message */}
      <div style={{ flex: 1, minWidth: 0 }}>
        <div
          style={{
            fontSize: "13px",
            fontWeight: 500,
            whiteSpace: "pre-wrap",
            overflowWrap: "anywhere",
            lineHeight: 1.45,
          }}
          title={message}
        >
          {message}
        </div>
        {error.code && (
          <div style={{ fontSize: "11px", opacity: 0.78, marginTop: "1px", fontVariantNumeric: "tabular-nums" }}>{error.code}</div>
        )}
      </div>

      {/* Actions */}
      <div style={{ display: "flex", alignItems: "center", gap: "6px", flexShrink: 0 }}>
        {onRetry && (
          <button
            type="button"
            onClick={onRetry}
            style={{
              padding: "5px 10px",
              borderRadius: "8px",
              border: "1px solid rgba(255,255,255,0.28)",
              background: "rgba(255,255,255,0.12)",
              color: "#fff",
              fontSize: "12px",
              fontWeight: 600,
              cursor: "pointer",
            }}
          >
            {t("common.retry")}
          </button>
        )}
        <button
          type="button"
          onClick={onClose}
          aria-label={t("common.close")}
          style={{
            width: "26px",
            height: "26px",
            borderRadius: "8px",
            border: "none",
            background: "rgba(255,255,255,0.08)",
            color: "#fff",
            display: "inline-flex",
            alignItems: "center",
            justifyContent: "center",
            cursor: "pointer",
            opacity: 0.88,
          }}
        >
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round">
            <path d="M18 6 6 18" />
            <path d="m6 6 12 12" />
          </svg>
        </button>
      </div>
    </div>
  );
}
