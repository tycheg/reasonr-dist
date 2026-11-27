package e2e

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
)

// TestExampleConfig: the example configuration builds into an engine.
func TestExampleConfig(t *testing.T) {
	t.Setenv("REASONR_JWT_SECRET", "s")
	t.Setenv("REASONR_MATCHING_KEY", "k")
	t.Setenv("REASONR_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err := kindtest.OpenConfig(filepath.Join("..", "engine.example.yaml"), kindtest.ModelDir("taxi")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REASONR_DSN", "postgres://app:secret@localhost:1/reasonr")
	t.Setenv("REASONR_AUDIT_DSN", "postgres://app:secret@localhost:1/audit")
	t.Setenv("VAULT_TOKEN", "t")
	key, err := os.ReadFile(engineKey(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REASONR_INTEGRATIONS_KEY", string(key))
	// The connections open lazily.
	if err := kindtest.OpenConfig(filepath.Join("..", "engine.postgres.yaml"), kindtest.ModelDir("taxi")); err != nil {
		t.Fatal(err)
	}
}
