package tool

import (
	"slices"
	"testing"
)

func TestWithEnvFiltersAndAppends(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "secret")
	t.Setenv("ARTEX_PG_DSN", "engine")
	t.Setenv("ARTEX_AGENT_PG_DSN", "reader")
	env := withEnv([]string{"ARTEX_TASK_ID=7"})
	if env == nil || slices.Contains(env, "ANTHROPIC_API_KEY=secret") {
		t.Fatalf("not filtered: %v", env)
	}
	if !slices.Contains(env, "ARTEX_PG_DSN=reader") || env[len(env)-1] != "ARTEX_TASK_ID=7" {
		t.Fatalf("unexpected: %v", env)
	}
	if withEnv(nil) == nil {
		t.Fatal("withEnv(nil) must not be nil")
	}
}
