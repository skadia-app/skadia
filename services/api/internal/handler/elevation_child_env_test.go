package handler

import (
	"slices"
	"testing"
)

func TestPSQLChildEnvSetsApplicationName(t *testing.T) {
	env := []string{"LANG=C", "PGAPPNAME=inherited", "TZ=UTC"}
	got := psqlChildEnv(env, "skadia-api:worker-1")
	want := []string{"LANG=C", "TZ=UTC", "PGAPPNAME=skadia-api:worker-1"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
	if got := psqlChildEnv(env, ""); !slices.Equal(got, env) {
		t.Fatalf("env without a name = %v, want it unchanged", got)
	}
}
