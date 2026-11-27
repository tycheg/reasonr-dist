// Package e2e tests the reasonrd distribution end to end: the server with
// the adapters this binary links (PostgreSQL, MongoDB, Kafka, Vault).
package e2e

import (
	"testing"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
)

// server runs reasonrd and returns its address and the stop function.
func server(t *testing.T, args ...string) (string, func()) {
	t.Helper()
	return kindtest.StartServer(t, args...)
}

func call(t *testing.T, base, method, path, who, body string) (int, string) {
	t.Helper()
	return kindtest.Call(t, base, method, path, who, body)
}

func runHTTP(t *testing.T, base, dir, tenant string) {
	t.Helper()
	kindtest.Scenarios(t, base, dir, tenant)
}
