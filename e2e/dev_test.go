package e2e

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
)

// TestDevPostgres: reasonrd dev with a platform's debugging configuration
// on PostgreSQL (a local KMS key that does not change between builds) — a
// model edit rebuilds the engine, and the data written before the edit is
// still there and readable after it: signing up the same customer again is
// the business error alreadyRegistered.
func TestDevPostgres(t *testing.T) {
	cfg, _ := pgSetup(t, "  default: {}")
	t.Setenv("REASONR_MODULES", kindtest.Modules())
	dir := filepath.Join(t.TempDir(), "taxi")
	if err := os.CopyFS(dir, os.DirFS(kindtest.ModelDir("taxi"))); err != nil {
		t.Fatal(err)
	}
	addr, err := kindtest.FreeAddr()
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + addr
	ctx, cancel := context.WithCancel(context.Background())
	var log kindtest.Buffer
	starts := make(chan struct{}, 10)
	done := make(chan int, 1)
	go func() {
		done <- kindtest.Serve(t, ctx, []string{"dev", "--config", cfg, "--listen", addr, "--watch", "20ms", dir}, os.Stdout, &log,
			func() { starts <- struct{}{} })
	}()
	defer func() {
		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("exit code %d", code)
			}
		case <-time.After(15 * time.Second):
			t.Error("reasonrd dev did not stop")
		}
		if t.Failed() {
			t.Log(log.String())
		}
	}()
	started := func() {
		t.Helper()
		select {
		case <-starts:
		case <-time.After(30 * time.Second):
			t.Fatal("the engine did not start")
		}
	}
	started()

	const c1 = "00000000-0000-4000-8000-0000000000c1"
	customer := "Test actor=Customer:" + c1
	signUp := func() (int, string) {
		return call(t, base, "POST", "/api/Customer/"+c1+"/SignUp", customer, `{"phoneNumber":"+79990000000"}`)
	}
	if code, body := signUp(); code != http.StatusOK {
		t.Fatalf("SignUp: %d %s", code, body)
	}
	types := filepath.Join(dir, "contexts", "Ordering", "types.rr")
	src, err := os.ReadFile(types)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(types, append(src, "\nvalue DevProbe\n  probe int\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	started()
	if code, body := signUp(); code != http.StatusUnprocessableEntity || !strings.Contains(body, "alreadyRegistered") {
		t.Fatalf("SignUp after the rebuild: %d %s", code, body)
	}
	if code, body := call(t, base, "GET", "/api/Customer/Profile", customer, ""); code != http.StatusOK || !strings.Contains(body, "+79990000000") {
		t.Fatalf("the profile after the rebuild (the personal data decrypts): %d %s", code, body)
	}
}
