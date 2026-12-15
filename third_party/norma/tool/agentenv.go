package tool

import "github.com/Autumn-27/norma/agentenv"

// withEnv returns the environment for a process an agent starts: the process
// environment filtered by agentenv (no LLM credentials, the agent DSN in place
// of the engine's) plus extra. It is never nil, so callers always set cmd.Env
// and a child never inherits the engine's unfiltered environment. os/exec keeps
// the last occurrence of a key, so extra overrides inherited entries.
func withEnv(extra []string) []string {
	return append(agentenv.Environ(), extra...)
}
