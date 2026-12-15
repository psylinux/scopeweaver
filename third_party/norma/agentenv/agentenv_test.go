package agentenv

import (
	"slices"
	"testing"
)

func TestFilterDropsLLMCredentials(t *testing.T) {
	got := Filter([]string{"PATH=/bin", "OPENAI_API_KEY=a", "ANTHROPIC_API_KEY=b", "OPENAI_API_TOKEN=c",
		"ANTHROPIC_API_TOKEN=d", "ARTEX_LLM_PROXY=e", "ARTEX_LLM_MODEL=m", "ARTEX_PG_DSN=engine"})
	want := []string{"PATH=/bin", "ARTEX_LLM_MODEL=m", "ARTEX_PG_DSN=engine"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFilterSwapsDSNWhenAgentDSNSet(t *testing.T) {
	got := Filter([]string{"ARTEX_PG_DSN=engine", "ARTEX_AGENT_PG_DSN=reader", "HOME=/root"})
	want := []string{"ARTEX_PG_DSN=reader", "HOME=/root"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFilterAddsDSNWhenEngineHasNone(t *testing.T) {
	got := Filter([]string{"ARTEX_AGENT_PG_DSN=reader"})
	if !slices.Equal(got, []string{"ARTEX_PG_DSN=reader"}) {
		t.Fatalf("got %v", got)
	}
}

func TestFilterKeepsValuesWithEquals(t *testing.T) {
	got := Filter([]string{"X=a=b", "ARTEX_PG_DSN=postgres://u:p@h/db?sslmode=disable"})
	want := []string{"X=a=b", "ARTEX_PG_DSN=postgres://u:p@h/db?sslmode=disable"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestEnvironUsesProcessEnv(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "secret")
	t.Setenv("ARTEX_PG_DSN", "engine")
	t.Setenv("ARTEX_AGENT_PG_DSN", "reader")
	env := Environ()
	if slices.Contains(env, "OPENAI_API_KEY=secret") || slices.Contains(env, "ARTEX_AGENT_PG_DSN=reader") {
		t.Fatalf("leaked: %v", env)
	}
	if !slices.Contains(env, "ARTEX_PG_DSN=reader") || slices.Contains(env, "ARTEX_PG_DSN=engine") {
		t.Fatalf("dsn not swapped: %v", env)
	}
}
