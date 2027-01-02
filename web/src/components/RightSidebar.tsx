import React from "react";
import { useI18n } from "../i18n";

type RightSidebarProps = {
  children?: React.ReactNode;
};

export function RightSidebar({ children }: RightSidebarProps) {
  const { t } = useI18n();
  return (
    <div style={{ flex: 1, minHeight: 0, display: "flex", flexDirection: "column" }}>
      <div
        className="mindfs-topbar"
        style={{
          height: "var(--mindfs-header-height, 44px)",
          padding: "0 16px",
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          borderBottom: "1px solid var(--border-color)",
          background: "var(--mindfs-sidebar-topbar-bg, var(--sidebar-bg))",
          position: "sticky",
          top: 0,
          zIndex: 2,
          boxSizing: "border-box",
        }}
      >
        <div
          style={{
            fontSize: "12px",
            fontWeight: 600,
            color: "var(--text-secondary)",
          }}
        >
          {t("sidebar.session")}
        </div>
      </div>
      <div style={{ flex: 1, minHeight: 0, overflow: "auto", padding: "12px 12px 16px" }}>{children}</div>
    </div>
  );
}
