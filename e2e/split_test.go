package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
	reasonrd "github.com/tycheg/reasonr-engine/server"
)

// TestSplitContexts checks extracting a bounded context (RFC §23.2): two
// engine processes on one PostgreSQL, Ordering and Auth in one, Dispatch
// in the other. An order opens a trip in the other process (the Dispatch
// ACL by an event from the outbox), the matching answer in the Dispatch
// process reaches the order (the Ordering ACL). A command of another
// bounded context gets 421.
func TestSplitContexts(t *testing.T) {
	dsn := os.Getenv("REASONR_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("REASONR_TEST_POSTGRES is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("split_%d", time.Now().UnixNano()%1e12)
	if _, err := conn.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "drop schema "+schema+" cascade")
		_ = conn.Close(context.Background())
	})
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	config := func(contexts string) string {
		cfg := filepath.Join(t.TempDir(), "engine.yaml")
		if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`
stores:
  main: { type: postgres, dsn: %q }
contexts: [%s]
ingress:
  - { type: http, listen: "127.0.0.1:0" }
crypto:
  kms: { type: local, key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" }
telemetry:
  logs: { level: warn }
`, dsn+sep+"search_path="+schema, contexts)), 0o644); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	model := kindtest.ModelDir("taxi")
	t.Setenv("REASONR_MODULES", kindtest.Modules())
	ordering, dispatch := config("Ordering, Auth"), config("Dispatch")
	var log kindtest.Buffer
	if code := reasonrd.Run(ctx, []string{"migrate", "--config", ordering, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("migrate: %d\n%s", code, log.String())
	}
	a, stopA := server(t, "--config", ordering, "--model", model, "--test")
	defer stopA()
	// The second process — after the first one has created the system tables.
	if code, _ := call(t, a, "GET", "/healthz", "", ""); code != 200 {
		t.Fatalf("the Ordering process: %d", code)
	}
	b, stopB := server(t, "--config", dispatch, "--model", model, "--test")
	defer stopB()

	const (
		c1 = "00000000-0000-4000-8000-0000000000c1"
		d1 = "00000000-0000-4000-8000-0000000000d1"
		o1 = "00000000-0000-4000-8000-0000000000a1"
	)
	cust, drv := "Test actor=Customer:"+c1, "Test actor=Driver:"+d1
	car := `{"plate":"A001AA77","model":"Kia Rio","carClass":"economy"}`
	for _, step := range []struct{ base, path, who, body string }{
		{b, "/api/Driver/" + d1 + "/Register", "Test role=admin", `{"driverName":"John","driverCar":` + car + `}`},
		{b, "/api/Driver/" + d1 + "/GoOnline", drv, ``},
		{a, "/api/Customer/" + c1 + "/SignUp", cust, `{"phoneNumber":"+79990000000"}`},
		{a, "/api/Customer/" + c1 + "/OrderTaxi", cust, `{"orderId":"` + o1 + `","orderRoute":{"from":{"lat":55.75,"lon":37.62},"to":{"lat":55.75,"lon":37.62},"distanceKm":3},"requestedClass":"economy"}`},
	} {
		if code, body := call(t, step.base, "POST", step.path, step.who, step.body); code != 200 {
			t.Fatalf("%s: %d %s", step.path, code, body)
		}
	}
	if code, body := call(t, a, "POST", "/api/Driver/"+d1+"/GoOffline", drv, ``); code != 421 {
		t.Fatalf("a Dispatch command in the Ordering process: %d %s", code, body)
	}
	// The Dispatch process opens the trip on the order event: the matching
	// answer repeats until it exists (on a trip not yet opened it does nothing).
	deadline := time.Now().Add(20 * time.Second)
	for {
		if code, body := call(t, b, "POST", "/api/Trip/"+o1+"/DriverFound", "Test role=matching", `{"driverId":"`+d1+`"}`); code != 200 {
			t.Fatalf("DriverFound: %d %s", code, body)
		}
		_, state := call(t, b, "GET", "/api/Driver/MyState", drv, "")
		_, card := call(t, a, "GET", "/api/Order/Card?orderId="+o1, cust, "")
		if strings.Contains(state, `"status":"offered"`) && strings.Contains(card, `"status":"offered"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the offer did not arrive: driver %s, order %s", state, card)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
