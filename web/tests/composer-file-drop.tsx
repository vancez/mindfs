import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { ActionBar } from "../src/components/ActionBar";
import { I18nProvider } from "../src/i18n";
import { bootstrapService } from "../src/services/bootstrap";
import { e2eeService } from "../src/services/e2ee";
import "../src/index.css";

bootstrapService.canUseProtectedAPI = () => true;
e2eeService.isRequired = () => false;
e2eeService.protectedFetch = (input, init) => fetch(input, init);
e2eeService.parseProtectedJSONResponse = (response) => response.json();

declare global {
  interface Window {
    __sentPayloads?: string[];
  }
}

window.__sentPayloads = [];

function Fixture() {
  const [sentCount, setSentCount] = useState(0);
  return (
    <I18nProvider>
      <div style={{ padding: "80px 16px 16px", minHeight: "100vh", background: "var(--content-bg)" }}>
        <div data-testid="sent-count">{sentCount}</div>
        <ActionBar
          onNewSession={() => {}}
          onSelectProject={() => {}}
          onSelectSession={() => {}}
          status="connected"
          currentRootId="root-1"
          onSendMessage={async (message) => {
            window.__sentPayloads?.push(message);
            setSentCount((v) => v + 1);
          }}
        />
      </div>
    </I18nProvider>
  );
}

const container = document.getElementById("root");
if (container) {
  createRoot(container).render(<Fixture />);
}
