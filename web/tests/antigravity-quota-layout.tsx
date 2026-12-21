import React from "react";
import { createRoot } from "react-dom/client";
import { AgentMemoryIndicator } from "../src/components/AgentMemoryIndicator";
import { AntigravityQuotaIndicator } from "../src/components/AntigravityQuotaIndicator";
import { SessionStatusBadge } from "../src/components/SessionStatusBadge";
import { I18nProvider } from "../src/i18n";
import { bootstrapService } from "../src/services/bootstrap";
import { e2eeService } from "../src/services/e2ee";
import "../src/index.css";

bootstrapService.canUseProtectedAPI = () => true;
e2eeService.protectedFetch = (input, init) => fetch(input, init);
e2eeService.parseProtectedJSONResponse = (response) => response.json();

const params = new URLSearchParams(window.location.search);
const compact = params.get("compact") !== "0";
const model = params.get("model") || "gemini-3";
const metrics = {
  model,
  effort: "high",
  contextWindow: { totalTokens: 176_000, modelContextWindow: 1_000_000 },
  tokenUsage: {
    inputTokens: 1_810_000,
    outputTokens: 7_840,
    cacheReadTokens: 1_810_000,
  },
};

function Fixture() {
  return (
    <I18nProvider>
      <div
        style={{
          width: "100%",
          minWidth: 0,
          padding: compact ? "120px 0 12px" : "120px 16px 12px",
          boxSizing: "border-box",
          background: "var(--content-bg)",
        }}
      >
        <div style={{ position: "relative", width: "100%", minWidth: 0 }}>
          <div
            data-testid="overlay-bar"
            style={{
              position: "absolute",
              left: compact ? "8px" : "2px",
              right: "8px",
              bottom: "100%",
              paddingBottom: "5px",
              zIndex: 7,
              minWidth: 0,
              display: "flex",
              alignItems: "flex-end",
              justifyContent: "space-between",
              flexWrap: "wrap",
              gap: "4px 6px",
            }}
          >
            <div style={{ display: "flex", alignItems: "flex-end", gap: "6px", minWidth: 0 }} />
            <div
              style={{
                display: "inline-flex",
                alignItems: "flex-end",
                flexWrap: "wrap",
                justifyContent: "flex-end",
                gap: "4px 5px",
                minWidth: 0,
                maxWidth: "100%",
              }}
            >
              <SessionStatusBadge metrics={metrics} compact={compact} />
              <div
                style={{
                  display: "inline-flex",
                  alignItems: "center",
                  flexWrap: "wrap",
                  justifyContent: "flex-end",
                  gap: "4px 5px",
                  minWidth: 0,
                }}
              >
                <AgentMemoryIndicator compact={compact} />
                <AntigravityQuotaIndicator agent="antigravity" model={model} compact={compact} />
              </div>
            </div>
          </div>
          <div
            style={{
              height: "44px",
              borderRadius: "14px",
              border: "1px solid var(--border-color)",
              background: "var(--panel-bg)",
            }}
          />
        </div>
      </div>
    </I18nProvider>
  );
}

createRoot(document.getElementById("root")!).render(<Fixture />);
