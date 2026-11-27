package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
	reasonrd "github.com/tycheg/reasonr-engine/server"
)

// TestAsyncProjectionsAndIntegrations is an end-to-end scenario: the
// dispatcher board OrderMart is stored asynchronously in a second
// PostgreSQL (its own schema), the event store is there too, external
// requests go to a recording integration service; a query with after sees
// its own command.
func TestAsyncProjectionsAndIntegrations(t *testing.T) {
	dsn := os.Getenv("REASONR_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("REASONR_TEST_POSTGRES is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	suffix := time.Now().UnixNano() % 1e12
	mainSchema, viewSchema := fmt.Sprintf("m_%d", suffix), fmt.Sprintf("v_%d", suffix)
	for _, s := range []string{mainSchema, viewSchema} {
		if _, err := conn.Exec(ctx, "create schema "+s); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, s := range []string{mainSchema, viewSchema} {
			_, _ = conn.Exec(context.Background(), "drop schema "+s+" cascade")
		}
		_ = conn.Close(context.Background())
	})
	var mu sync.Mutex
	var paths []string
	integrations := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+" "+r.Header.Get("Idempotency-Key"))
		mu.Unlock()
	}))
	defer integrations.Close()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	cfg := filepath.Join(t.TempDir(), "engine.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`
stores:
  main:  { type: postgres, dsn: %q }
  views: { type: postgres, dsn: %q }
state: main
projections:
  OrderMart: views
events: views
integrations:
  auth: { key_file: %q }
  default: { type: http, url: %q }
bus:
  type: log
  notifications: true
ingress:
  - { type: http, listen: "127.0.0.1:0" }
crypto:
  kms: { type: local, key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" }
  forget_log: views
telemetry:
  logs: { level: warn }
`, dsn+sep+"search_path="+mainSchema, dsn+sep+"search_path="+viewSchema, engineKey(t), integrations.URL)), 0o644); err != nil {
		t.Fatal(err)
	}
	model := kindtest.ModelDir("taxi")
	var log kindtest.Buffer
	if code := reasonrd.Run(ctx, []string{"migrate", "--config", cfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("migrate: %d\n%s", code, log.String())
	}
	base, stop := server(t, "--config", cfg, "--model", model, "--test")
	defer stop()
	const (
		c1 = "00000000-0000-4000-8000-0000000000c1"
		o1 = "00000000-0000-4000-8000-0000000000a1"
	)
	cust := "Test actor=Customer:" + c1
	if code, body := call(t, base, "POST", "/api/Customer/"+c1+"/SignUp", cust, `{"phoneNumber":"+79990000000"}`); code != 200 {
		t.Fatalf("SignUp: %d %s", code, body)
	}
	ride := `{"orderId":"` + o1 + `","orderRoute":{"from":{"lat":55.75,"lon":37.62},"to":{"lat":55.75,"lon":37.62},"distanceKm":3},"requestedClass":"economy"}`
	code, body := call(t, base, "POST", "/api/Customer/"+c1+"/OrderTaxi", cust, ride)
	if code != 200 {
		t.Fatalf("OrderTaxi: %d %s", code, body)
	}
	pos := body[strings.Index(body, `"position":"`)+12:]
	pos = pos[:strings.Index(pos, `"`)]
	code, body = call(t, base, "GET", "/api/OrderMart/Board?wanted=searching&size=10&after="+pos, "Test role=dispatcher", "")
	if code != 200 || !strings.Contains(body, o1) {
		t.Fatalf("Board with after: %d %s", code, body)
	}
	// The board rows are only in the second store.
	var inMain, inViews int
	_ = conn.QueryRow(ctx, "select count(*) from "+mainSchema+".p_ordering__order_mart").Scan(&inMain)
	if err := conn.QueryRow(ctx, "select count(*) from "+viewSchema+".p_ordering__order_mart").Scan(&inViews); err != nil || inMain != 0 || inViews != 1 {
		t.Fatalf("board rows: %d in the main store, %d in the second (%v)", inMain, inViews, err)
	}
	placed, _ := strconv.ParseInt(pos, 10, 64)
	deadline := time.Now().Add(10 * time.Second) // the request is sent, the events are written and published
	for {
		mu.Lock()
		n := len(paths)
		mu.Unlock()
		var events int
		var published int64
		_ = conn.QueryRow(ctx, "select count(*) from "+viewSchema+".ev_events").Scan(&events)
		_ = conn.QueryRow(ctx, "select position from "+mainSchema+".rt_cursors where consumer = 'bus'").Scan(&published)
		if n >= 1 && events >= 2 && published >= placed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d external requests, %d events, bus cursor %d (order position %s)", n, events, published, pos)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.HasPrefix(paths[0], "/requests/Matching/findDriver ") || len(paths[0]) < len("/requests/Matching/findDriver x") {
		t.Fatalf("the request to the integration service: %v", paths)
	}
	if code := reasonrd.Run(ctx, []string{"dispatch", "retry", "--config", cfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("dispatch retry: %d\n%s", code, log.String())
	}
	_ = io.Discard
}
