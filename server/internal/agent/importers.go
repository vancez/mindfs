package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/antigravity"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	agenttypes "mindfs/server/internal/agent/types"
)

func (p *Pool) NewExternalSessionImporter(def Definition) (agenttypes.ExternalSessionImporter, error) {
	var rt *antigravity.Runtime
	if p != nil {
		rt = p.antigravity
	}
	return newExternalSessionImporter(def, rt)
}

func NewExternalSessionImporter(def Definition) (agenttypes.ExternalSessionImporter, error) {
	return newExternalSessionImporter(def, nil)
}

func newExternalSessionImporter(def Definition, agyRuntime *antigravity.Runtime) (agenttypes.ExternalSessionImporter, error) {
	agentName := strings.TrimSpace(def.Name)
	if agentName == "" {
		return nil, errors.New("agent name required")
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	switch protocol {
	case ProtocolClaudeSDK:
		return claude.NewImporter(claude.ImporterOptions{
			AgentName: agentName,
		}), nil
	case ProtocolCodexSDK:
		return codex.NewImporter(codex.ImporterOptions{
			AgentName: agentName,
		}), nil
	case ProtocolAntigravityRPC:
		return antigravity.NewImporter(antigravity.ImporterOptions{
			AgentName: agentName,
			Command:   strings.TrimSpace(def.Command),
			Args:      append([]string{}, def.Args...),
			Env:       cloneEnv(def.Env),
			Runtime:   agyRuntime,
		}), nil
	case ProtocolACP:
		return acp.NewImporter(acp.ImporterOptions{
			AgentName: agentName,
			Command:   strings.TrimSpace(def.Command),
			Args:      append([]string{}, def.Args...),
			Env:       cloneEnv(def.Env),
			ResolveCwd: func(rootPath string) string {
				return def.ResolveCwd(rootPath)
			},
		}), nil
	default:
		return nil, errors.New("unsupported agent protocol: " + string(protocol))
	}
}

func NormalizeComparablePath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	candidate := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil && strings.TrimSpace(resolved) != "" {
		candidate = resolved
	}
	if abs, err := filepath.Abs(candidate); err == nil {
		candidate = abs
	}
	return filepath.Clean(candidate)
}

func UserHomeDir() string {
	home, _ := os.UserHomeDir()
	return strings.TrimSpace(home)
}
