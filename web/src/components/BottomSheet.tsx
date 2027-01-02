import React, { useEffect, useState } from "react";

type BottomSheetProps = {
  isOpen: boolean;
  onClose: () => void;
  children: React.ReactNode;
  footer?: React.ReactNode;
  onExpand?: () => void;
};

export function BottomSheet({
  isOpen,
  onClose,
  children,
  footer,
  onExpand,
}: BottomSheetProps) {
  const [isAnimating, setIsAnimating] = useState(false);
  const [isMobile, setIsMobile] = useState(window.innerWidth < 768);

  useEffect(() => {
    const handleResize = () => setIsMobile(window.innerWidth < 768);
    window.addEventListener("resize", handleResize);
    if (isOpen) setIsAnimating(true);
    return () => window.removeEventListener("resize", handleResize);
  }, [isOpen]);

  if (!isOpen && !isAnimating) return null;

  const pcStyles: React.CSSProperties = {
    position: "absolute",
    left: 0,
    right: 0,
    bottom: 0,
    width: "100%",
    height: "75vh",
    maxHeight: "100%",
    borderRadius: "18px 18px 0 0",
    opacity: isOpen ? 1 : 0,
    pointerEvents: isOpen ? "auto" : "none",
    transform: isOpen ? "translateY(0)" : "translateY(20px)",
  };

  const mobileStyles: React.CSSProperties = {
    position: "fixed",
    left: 0,
    right: 0,
    bottom: 0,
    width: "100%",
    height: "75vh",
    // AppShell's main (contain: paint) is the fixed-position containing block.
    // Cap the original height to its available space when the IME shrinks it.
    maxHeight: "100%",
    // Keep the last row of content clear of the system navigation bar.
    paddingBottom: "var(--mindfs-safe-area-bottom, env(safe-area-inset-bottom, 0px))",
    borderTopLeftRadius: "22px",
    borderTopRightRadius: "22px",
    transform: isOpen ? "translateY(0)" : "translateY(100%)",
  };

  return (
    <>
      {/* Overlay: 点击抽屉外任意区域关闭（包含空白、文件区、会话列表区） */}
      <div
        style={{
          position: "fixed",
          inset: 0,
          background: isMobile ? "rgba(15, 23, 42, 0.38)" : "transparent",
          backdropFilter: isMobile ? "blur(4px)" : undefined,
          WebkitBackdropFilter: isMobile ? "blur(4px)" : undefined,
          zIndex: 1000,
          opacity: isOpen ? 1 : 0,
          transition: "opacity 220ms cubic-bezier(0.22, 1, 0.36, 1)",
          pointerEvents: isOpen ? "auto" : "none",
        }}
        onClick={onClose}
      />

      {/* Drawer Panel */}
      <div
        style={{
          background: "var(--panel-bg, #ffffff)",
          color: "var(--text-primary)",
          boxShadow: "0 -10px 36px rgba(15, 23, 42, 0.14)",
          borderTop: "1px solid var(--panel-border)",
          zIndex: 1001,
          display: "flex",
          flexDirection: "column",
          transition: "transform 260ms cubic-bezier(0.22, 1, 0.36, 1), opacity 220ms cubic-bezier(0.22, 1, 0.36, 1)",
          overflow: "hidden",
          ...(isMobile ? mobileStyles : pcStyles),
        }}
        onTransitionEnd={() => {
          if (!isOpen) setIsAnimating(false);
        }}
      >
        {/* Handle Area */}
        <div
          style={{
            width: "100%",
            height: isMobile ? "22px" : "16px",
            display: "flex",
            justifyContent: "center",
            alignItems: "center",
            cursor: "ns-resize",
            flexShrink: 0,
            touchAction: "none",
          }}
          onClick={onExpand}
        >
          <div
            style={{
              width: "40px",
              height: "4px",
              background: "var(--border-strong, rgba(148, 163, 184, 0.45))",
              borderRadius: "999px",
            }}
          />
        </div>

        {/* Content */}
        <div style={{ flex: 1, display: "flex", overflow: "hidden", minHeight: 0 }}>
          {children}
        </div>

        {/* Optional Footer */}
        {footer && (
          <div style={{ borderTop: "1px solid var(--border-color)", background: "var(--panel-bg, #ffffff)" }}>
            {footer}
          </div>
        )}
      </div>
    </>
  );
}
