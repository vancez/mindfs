import React from "react";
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

const INPUT_HISTORY = [
  "older single",
  "hist line 1\nhist line 2\nhist line 3",
];

function Fixture() {
  return (
    <I18nProvider>
      <div
        style={{
          width: "460px",
          padding: "40px 12px 12px",
          minHeight: "100vh",
          background: "var(--content-bg)",
          boxSizing: "border-box",
        }}
      >
        <ActionBar
          onNewSession={() => {}}
          onSelectProject={() => {}}
          onSelectSession={() => {}}
          status="connected"
          currentRootId="root-1"
          inputHistory={INPUT_HISTORY}
          onSendMessage={async () => {}}
        />
      </div>
    </I18nProvider>
  );
}

const container = document.getElementById("root");
if (container) {
  createRoot(container).render(<Fixture />);
}
