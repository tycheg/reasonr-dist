package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
)

// TestScenariosHTTPPostgres: the taxi tests (base and acme) and the bank
// tests pass on --driver api over PostgreSQL.
func TestScenariosHTTPPostgres(t *testing.T) {
	for _, mod := range []struct {
		dir     string
		tenants []string
	}{{"taxi", []string{"", "acme"}}, {"bank", []string{""}}} {
		cfg := pgConfig(t, "  default: {}")
		dir := kindtest.ModelDir(mod.dir)
		base, stop := server(t, "--config", cfg, "--model", dir, "--test")
		for _, tn := range mod.tenants {
			runHTTP(t, base, dir, tn)
		}
		stop()
	}
}

// TestScenariosHTTPMongo: the same tests through the HTTP API on MongoDB.
func TestScenariosHTTPMongo(t *testing.T) {
	uri := os.Getenv("REASONR_TEST_MONGODB")
	if uri == "" {
		t.Skip("REASONR_TEST_MONGODB is not set")
	}
	for i, mod := range []struct {
		dir     string
		tenants []string
	}{{"taxi", []string{"", "acme"}}, {"bank", []string{""}}} {
		db := fmt.Sprintf("rd_%d_%d", time.Now().UnixNano()%1e9, i)
		t.Cleanup(func() {
			if client, err := mongo.Connect(options.Client().ApplyURI(uri)); err == nil {
				_ = client.Database(db).Drop(context.Background())
				_ = client.Disconnect(context.Background())
			}
		})
		cfg := filepath.Join(t.TempDir(), "engine.yaml")
		if err := os.WriteFile(cfg, []byte(fmt.Sprintf("stores:\n  main: { type: mongodb, uri: %q, database: %s }\ningress:\n  - { type: http, listen: \"127.0.0.1:0\" }\ntelemetry:\n  logs: { level: error }\n", uri, db)), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := kindtest.ModelDir(mod.dir)
		base, stop := server(t, "--config", cfg, "--model", dir, "--test")
		for _, tn := range mod.tenants {
			runHTTP(t, base, dir, tn)
		}
		stop()
	}
}
