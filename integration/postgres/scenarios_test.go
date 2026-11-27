package postgres_test

import (
	"context"
	"testing"

	reasonr "github.com/tycheg/reasonr-compiler"
	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	"github.com/tycheg/reasonr-engine/port"
	postgres "github.com/tycheg/reasonr-postgres/src"
)

// TestScenarios: the acceptance tests of the RFC examples (the taxi with
// the acme tenant and the bank) pass on the kernel with the PostgreSQL
// store as in memory, including the determinism check. Each test runs in
// its own database schema.
func TestScenarios(t *testing.T) {
	dsn(t)
	for _, c := range []struct{ dir, tenant string }{{"taxi", ""}, {"taxi", "acme"}, {"bank", ""}} {
		t.Run(c.dir+c.tenant, func(t *testing.T) {
			m, err := reasonr.Build(kindtest.ModelDir(c.dir), reasonr.Options{Extension: c.tenant, Test: true})
			if err != nil {
				t.Fatalf("model: %v", err)
			}
			var prev kindtest.RowStore
			backend := func(cat kind.Catalog) kindtest.Backend {
				if prev != nil {
					raw(prev).Pool().Close() // the tests run in turn: the previous one's connections are not needed
				}
				sc, err := cat.Schema(port.DefaultTenant)
				if err != nil {
					t.Fatal(err)
				}
				s := wrap(postgres.New(testPool(t, false), postgres.Options{}), cat)
				if err := s.EnsureSchema(context.Background(), "base", sc, []port.Tenant{port.DefaultTenant}); err != nil {
					t.Fatal(err)
				}
				prev = s
				return s
			}
			tests, failed, text, err := kindtest.RunModelTests(context.Background(), m, backend)
			if err != nil {
				t.Fatal(err)
			}
			if tests == 0 || failed > 0 {
				t.Fatalf("tests %d, failed %d:\n%s", tests, failed, text)
			}
			t.Logf("tests: %d", tests)
		})
	}
}
