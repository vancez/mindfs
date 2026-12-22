import React from "react";
import { createRoot } from "react-dom/client";
import { ActionBar } from "../src/components/ActionBar";
import { I18nProvider } from "../src/i18n";
import { bootstrapService } from "../src/services/bootstrap";
import { e2eeService } from "../src/services/e2ee";
import "../src/index.css";

bootstrapService.canUseProtectedAPI = () => true;
e2eeService.protectedFetch = (input, init) => fetch(input, init);
e2eeService.parseProtectedJSONResponse = (response) => response.json();

function Fixture() {
  return (
    <I18nProvider>
      <div
        style={{
          height: "100%",
          width: "100%",
          display: "flex",
          flexDirection: "column",
          justifyContent: "flex-end",
          background: "var(--content-bg)",
        }}
      >
        <div style={{ flex: 1 }} />
        <ActionBar
          currentRootId="mindfs"
          currentRootIsGitRepo
          status="connected"
          onNewSession={() => {}}
          onSelectProject={() => {}}
          onSelectSession={() => {}}
        />
      </div>
    </I18nProvider>
  );
}

createRoot(document.getElementById("root")!).render(<Fixture />);
