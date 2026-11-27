package e2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
	reasonrd "github.com/tycheg/reasonr-engine/server"
)

// End-to-end tests of reasonrd on PostgreSQL (REASONR_TEST_POSTGRES): the
// taxi API with the LISTEN/NOTIFY hub, data surviving a restart,
// migrations. Each test runs in its own database schema.

func pgConfig(t *testing.T, tenantsYAML string) string {
	cfg, _ := pgSetup(t, tenantsYAML)
	return cfg
}

// pgSetup creates the database schemas of the main store and of the forget
// journal (audit) and a configuration on them; it returns its path and the
// main store DSN.
func pgSetup(t *testing.T, tenantsYAML string) (cfg, mainDSN string) {
	return pgSetupWith(t, tenantsYAML, "")
}

// pgSetupWith is pgSetup with the sections extra at the end of the configuration.
func pgSetupWith(t *testing.T, tenantsYAML, extra string) (cfg, mainDSN string) {
	dsn := os.Getenv("REASONR_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("REASONR_TEST_POSTGRES is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("rd_%d", time.Now().UnixNano()%1e12)
	if _, err := conn.Exec(ctx, "create schema "+schema+"; create schema "+schema+"_audit"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "drop schema "+schema+" cascade; drop schema "+schema+"_audit cascade")
		_ = conn.Close(context.Background())
	})
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	mainDSN = dsn + sep + "search_path=" + schema
	cfg = filepath.Join(t.TempDir(), "engine.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`
stores:
  main: { type: postgres, dsn: %q }
  audit: { type: postgres, dsn: %q }
state: main
notifications:
  hub: { type: postgres }
  delivery: [websocket, longpoll]
ingress:
  - { type: http, listen: "127.0.0.1:0" }
tenants:
%s
crypto:
  kms: { type: local, key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" }
  forget_log: audit
telemetry:
  logs: { level: warn }
%s`, mainDSN, dsn+sep+"search_path="+schema+"_audit", tenantsYAML, extra)), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfg, mainDSN
}

func TestPostgresServer(t *testing.T) {
	cfg := pgConfig(t, "  default: {}\n  acme-prod: { extension: acme }")
	model := kindtest.ModelDir("taxi")
	args := []string{"--config", cfg, "--model", model, "--test", "--roles", "api,timers"}
	const (
		c1 = "00000000-0000-4000-8000-0000000000c1"
		d1 = "00000000-0000-4000-8000-0000000000d1"
		o1 = "00000000-0000-4000-8000-0000000000a1"
	)
	cust, drv := "Test actor=Customer:"+c1, "Test actor=Driver:"+d1
	base, stop := server(t, args...)
	must := func(code int, body string) string {
		t.Helper()
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		return body
	}
	must(call(t, base, "POST", "/api/Customer/"+c1+"/SignUp", cust, `{"phoneNumber":"+79990000000"}`))
	must(call(t, base, "POST", "/api/Driver/"+d1+"/Register", "Test role=admin",
		`{"driverName":"John","driverCar":{"plate":"A001AA77","model":"Kia Rio","carClass":"economy"}}`))
	must(call(t, base, "POST", "/api/Driver/"+d1+"/GoOnline", drv, ``))
	// A browser passes credentials in the subprotocol (RFC §22).
	read, closeWS, err := kindtest.DialWebSocket(context.Background(), "ws"+strings.TrimPrefix(base, "http")+"/api/ws",
		http.Header{"Sec-WebSocket-Protocol": {"reasonr, test." + base64.RawURLEncoding.EncodeToString([]byte(strings.TrimPrefix(drv, "Test ")))}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeWS()
	ride := `{"orderId":"` + o1 + `","orderRoute":{"from":{"lat":55.75,"lon":37.62},"to":{"lat":55.75,"lon":37.62},"distanceKm":3},"requestedClass":"economy"}`
	if body := must(call(t, base, "POST", "/api/Customer/"+c1+"/OrderTaxi", cust, ride)); !strings.Contains(body, `"orderPlaced"`) {
		t.Fatalf("the notification to the initiator: %s", body)
	}
	must(call(t, base, "POST", "/api/Trip/"+o1+"/DriverFound", "Test role=matching", `{"driverId":"`+d1+`"}`))
	got := make(chan string, 1)
	go func() {
		b, _ := read()
		got <- string(b)
	}()
	select {
	case b := <-got:
		if !strings.Contains(b, `"newOffer"`) {
			t.Fatalf("WebSocket: %s", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the notification through the PostgreSQL hub did not arrive")
	}
	must(call(t, base, "POST", "/api/Driver/"+d1+"/Accept", drv, ``))
	if body := must(call(t, base, "GET", "/api/Order/Card?orderId="+o1, cust, ``)); !strings.Contains(body, `"status":"assigned"`) {
		t.Fatalf("Card: %s", body)
	}
	// The screen data of the passenger app (RFC §22).
	if body := must(call(t, base, "GET", "/app/Taxi/MyOrder?orderId="+o1, cust, ``)); !strings.Contains(body, `"status":"assigned"`) {
		t.Fatalf("MyOrder data: %s", body)
	}
	// Tenant acme-prod has its own data.
	if code, body := call(t, base, "GET", "/api/Order/Card?orderId="+o1, cust+" tenant=acme-prod", ``); code != 422 {
		t.Fatalf("Card in acme-prod: %d %s", code, body)
	}
	_ = closeWS()
	stop()

	// After a restart the data is in place, the schema is compatible.
	base, stop = server(t, args...)
	if body := must(call(t, base, "GET", "/api/Order/Card?orderId="+o1, cust, ``)); !strings.Contains(body, `"status":"assigned"`) {
		t.Fatalf("Card after a restart: %s", body)
	}
	stop()

	var log kindtest.Buffer
	if code := reasonrd.Run(context.Background(), []string{"migrate", "--config", cfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("migrate: %d\n%s", code, log.String())
	}
	if code := reasonrd.Run(context.Background(), []string{"migrate", "--config", cfg, "--model", model, "--run", "nope"}, os.Stdout, &log); code != 1 {
		t.Fatalf("migrate --run nope: %d", code)
	}
	if code := reasonrd.Run(context.Background(), []string{"timers", "retry", "--config", cfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("timers retry: %d\n%s", code, log.String())
	}
}

// TestIncompatibleModel: a model incompatible with the stored data does not
// start.
func TestIncompatibleModel(t *testing.T) {
	cfg := pgConfig(t, "  default: {}")
	dir := t.TempDir()
	write := func(src string) {
		if err := os.WriteFile(filepath.Join(dir, "item.rr"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("role admin\n\naggregate Item\n  id string\n  qty int\n\n  command(admin) Put(n int)\n    put(n: n)\n\n  event put(n int)\n    qty = n\n")
	var log kindtest.Buffer
	if code := reasonrd.Run(context.Background(), []string{"migrate", "--config", cfg, "--model", dir}, os.Stdout, &log); code != 0 {
		t.Fatalf("the first version: %d\n%s", code, log.String())
	}
	write("role admin\n\naggregate Item\n  id string\n  qty string\n\n  command(admin) Put(n string)\n    put(n: n)\n\n  event put(n string)\n    qty = n\n")
	if code := reasonrd.Run(context.Background(), []string{"migrate", "--config", cfg, "--model", dir}, os.Stdout, &log); code != 1 ||
		!strings.Contains(log.String(), "a manual migration is needed") {
		t.Fatalf("an incompatible version: %d\n%s", code, log.String())
	}
}
