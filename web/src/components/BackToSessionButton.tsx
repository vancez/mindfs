import React, { useEffect, useState } from "react";
import { useI18n } from "../i18n";

type BackToSessionButtonProps = {
  onClick: () => void;
  sessionName?: string;
  compact?: boolean;
};

export function BackToSessionButton({
  onClick,
  sessionName,
  compact,
}: BackToSessionButtonProps) {
  const { t } = useI18n();
  const [narrowViewport, setNarrowViewport] = useState(() =>
    typeof window !== "undefined" ? window.innerWidth < 768 : false,
  );
  useEffect(() => {
    if (compact !== undefined || typeof window === "undefined") {
      return;
    }
    const media = window.matchMedia("(max-width: 767px)");
    const update = () => setNarrowViewport(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, [compact]);

  const isCompact = compact ?? narrowViewport;
  const title = sessionName
    ? t("navigation.backToSessionWithName", { name: sessionName })
    : t("navigation.backToSession");

  return (
    <button
      type="button"
      data-back-to-session="true"
      onClick={(event) => {
        event.preventDefault();
        event.stopPropagation();
        onClick();
      }}
      aria-label={title}
      title={title}
      style={{
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        gap: "4px",
        height: "24px",
        minWidth: "24px",
        padding: isCompact ? "0 6px" : "0 8px",
        marginRight: "8px",
        borderRadius: "6px",
        border: "1px solid rgba(59, 130, 246, 0.24)",
        background: "rgba(59, 130, 246, 0.08)",
        color: "var(--accent-color)",
        cursor: "pointer",
        fontSize: "12px",
        fontWeight: 500,
        lineHeight: 1,
        flexShrink: 0,
        whiteSpace: "nowrap",
        transition: "background 0.15s ease, border-color 0.15s ease",
      }}
      onMouseEnter={(event) => {
        event.currentTarget.style.background = "rgba(59, 130, 246, 0.14)";
        event.currentTarget.style.borderColor = "rgba(59, 130, 246, 0.4)";
      }}
      onMouseLeave={(event) => {
        event.currentTarget.style.background = "rgba(59, 130, 246, 0.08)";
        event.currentTarget.style.borderColor = "rgba(59, 130, 246, 0.24)";
      }}
    >
      <svg
        width="13"
        height="13"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="2.2"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <path d="M19 12H5" />
        <path d="m12 19-7-7 7-7" />
      </svg>
      {!isCompact ? <span>{t("navigation.backToSession")}</span> : null}
    </button>
  );
}
