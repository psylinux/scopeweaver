// Package agentenv builds the environment of every process an agent can start:
// shell commands, background tasks, PTY sessions, stdio MCP servers and custom
// Python tools. Those processes run code the model wrote, so they must not
// inherit the credentials the engine itself runs on.
package agentenv

import (
	"os"
	"strings"
)

// DSNEnv names the database DSN that agent processes receive as ARTEX_PG_DSN
// in place of the engine's own (a read-only role, for example). When it is
// unset they keep the engine's DSN, so an install without the reduced role
// behaves exactly as before.
const DSNEnv = "ARTEX_AGENT_PG_DSN"

const engineDSNEnv = "ARTEX_PG_DSN"

// dropped lists variables agent processes never inherit: the LLM provider
// credentials and proxy the engine uses to reach the model, and DSNEnv itself.
// Agents work against targets; they never call the model directly.
var dropped = map[string]bool{
	"OPENAI_API_KEY":      true,
	"OPENAI_API_TOKEN":    true,
	"ANTHROPIC_API_KEY":   true,
	"ANTHROPIC_API_TOKEN": true,
	"ARTEX_LLM_PROXY":     true,
	DSNEnv:                true,
}

// Filter returns base (KEY=VALUE pairs) as an agent process sees it: the
// dropped names removed, and ARTEX_PG_DSN replaced by the DSNEnv value when
// that is set.
func Filter(base []string) []string {
	agentDSN := ""
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok && k == DSNEnv {
			agentDSN = v
		}
	}
	out := make([]string, 0, len(base)+1)
	swapped := false
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if dropped[k] {
			continue
		}
		if k == engineDSNEnv && agentDSN != "" {
			kv = engineDSNEnv + "=" + agentDSN
			swapped = true
		}
		out = append(out, kv)
	}
	if agentDSN != "" && !swapped {
		out = append(out, engineDSNEnv+"="+agentDSN)
	}
	return out
}

// Environ is Filter applied to the current process environment.
func Environ() []string { return Filter(os.Environ()) }
