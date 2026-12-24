import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const fileTree = readFileSync(new URL("../src/components/FileTree.tsx", import.meta.url), "utf8");
const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
const agentsService = readFileSync(new URL("../src/services/agents.ts", import.meta.url), "utf8");
const candidatesService = readFileSync(new URL("../src/services/candidates.ts", import.meta.url), "utf8");
const actionBar = readFileSync(new URL("../src/components/ActionBar.tsx", import.meta.url), "utf8");
const zhCN = readFileSync(new URL("../src/i18n/locales/zh-CN.ts", import.meta.url), "utf8");
const enUS = readFileSync(new URL("../src/i18n/locales/en-US.ts", import.meta.url), "utf8");

const serverCandidates = readFileSync(new URL("../../server/internal/api/usecase/candidates.go", import.meta.url), "utf8");
const serverAppContext = readFileSync(new URL("../../server/internal/api/appcontext.go", import.meta.url), "utf8");
const serverHttp = readFileSync(new URL("../../server/internal/api/http.go", import.meta.url), "utf8");
const serverAgentConfig = readFileSync(new URL("../../server/internal/api/agent_config.go", import.meta.url), "utf8");
const serverProbe = readFileSync(new URL("../../server/internal/agent/probe.go", import.meta.url), "utf8");
const serverApp = readFileSync(new URL("../../server/app/server.go", import.meta.url), "utf8");

assert.match(
  zhCN,
  /"fileTree\.menu\.refreshAgents": "重新探测"/,
  "Chinese sidebar menu should label the re-probe action",
);

assert.match(
  enUS,
  /"fileTree\.menu\.refreshAgents": "Re-probe"/,
  "English sidebar menu should label the re-probe action",
);

assert.match(
  fileTree,
  /onRefreshAgents\?: \(\) => void \| Promise<void>/,
  "FileTree should expose a global agent refresh callback",
);

assert.match(
  fileTree,
  /data-menu-category="agents"[\s\S]*?refreshAgentsFromMenu\(\)[\s\S]*?refreshingAgents \? <RestartSpinner \/> : null/,
  "Sidebar Agent management should render a global refresh button with spinner state",
);

assert.match(
  app,
  /import \{ fetchAgents, refreshAgents, restartAgent, type AgentStatus \} from "\.\/services\/agents";/,
  "App should import the global refreshAgents service",
);

assert.match(
  app,
  /onRefreshAgents=\{handleRefreshAgents\}/,
  "App should pass the global refresh handler to FileTree",
);

assert.match(
  agentsService,
  /export async function refreshAgents\(\): Promise<\{ refreshed: boolean \}> \{\s*return protectedJSON<\{ refreshed: boolean \}>\(appPath\("\/api\/agents\/refresh"\), \{\s*method: "POST",\s*\}\);\s*\}/,
  "agents service should call the global refresh endpoint",
);

assert.match(
  candidatesService,
  /if \(params\.type === "skill" && params\.sessionKey\) \{\s*search\.set\("session_key", params\.sessionKey\);\s*\}/,
  "candidate requests should forward the active session key for skill lookups",
);

assert.match(
  actionBar,
  /sessionKey: activeToken\.type === "slash" && mode !== "command" \? activeSessionKey : undefined,/,
  "ActionBar should pass the active session key with slash-triggered candidate requests",
);

assert.match(
  serverHttp,
  /r\.Post\("\/api\/agents\/refresh", h\.protectedEndpoint\(h\.handleAgentRefresh\)\)/,
  "server should expose the global agent refresh endpoint",
);

assert.match(
  serverHttp,
  /sessionKey := strings\.TrimSpace\(r\.URL\.Query\(\)\.Get\("session_key"\)\)/,
  "candidate HTTP handler should read session_key",
);

assert.match(
  serverAgentConfig,
  /func \(h \*HTTPHandler\) handleAgentRefresh\([\s\S]*?ReloadAgentConfig\(ctx\)[\s\S]*?pool\.UpdateConfig\(cfg\)[\s\S]*?SetConfig\(&cfg\)[\s\S]*?RefreshAll\(ctx\)/,
  "re-probe handler should reload agent config, apply it, then re-probe all configured agents",
);

assert.match(
  serverApp,
  /ReloadAgentConfig:\s*reloadAgentConfig/,
  "server should wire the reloadable agent config into AppContext",
);

assert.match(
  serverApp,
  /reloadAgentConfig := func\(reloadCtx context\.Context\) \(agent\.Config, error\) \{[\s\S]*?agent\.LoadConfigWithExtra\(opts\.AgentConfigPath\)/,
  "reloadAgentConfig should re-read agents config from disk including extra config",
);

assert.match(
  serverProbe,
  /func \(p \*Prober\) RefreshAll\(ctx context\.Context\) \{[\s\S]*?probeConfiguredAgentsWithWait\(ctx, defs, true\)/,
  "prober RefreshAll should wait for re-probes without touching user runtimes",
);

const refreshAllBody = serverProbe.match(/func \(p \*Prober\) RefreshAll\(ctx context\.Context\) \{[\s\S]*?\n\}\n/);
assert.ok(refreshAllBody, "probe.go should define RefreshAll");
assert.match(
  refreshAllBody[0],
  /agentDefinitionProtocol\(def\.Name, def\) != ProtocolClaudeSDK[\s\S]*?ClearProbeSession\(def\.Name\)/,
  "RefreshAll should reset only Claude probe sessions so a fresh CLI process reloads skills",
);
assert.doesNotMatch(
  refreshAllBody[0],
  /KillAgentProcess|pool\.Close|ProtocolACP|ProtocolAntigravityRPC|ClearProbeSession\(status/,
  "RefreshAll should leave non-Claude agent servers and user runtimes untouched",
);

assert.match(
  serverCandidates,
  /type SessionCommandsFunc func\(ctx context\.Context, rootID, sessionKey, agentName string\) \(\[\]agenttypes\.CommandInfo, bool\)/,
  "slash candidates should accept a live session command resolver",
);

assert.match(
  serverCandidates,
  /func \(p \*SlashCommandCandidateProvider\) resolveCommands\([\s\S]*?p\.getSessionCommands\(sessionCtx, root\.ID, sessionKey, agentName\)[\s\S]*?p\.getStatus\(agentName\)/,
  "slash candidates should prefer live session commands and fall back to probe status",
);

assert.match(
  serverAppContext,
  /pool\.Get\(usecase\.AgentPoolSessionKey\(sessionKey, agentName\)\)[\s\S]*?sess\.ListCommands\(ctx\)/,
  "candidate registry should resolve commands from the live session runtime",
);
