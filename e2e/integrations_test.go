package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
	reasonrd "github.com/tycheg/reasonr-engine/server"
)

// engineKey writes the engine's JWT signing key (EC P-256, PKCS #8) to a
// temporary file and returns its path.
func engineKey(t *testing.T) string {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	path := filepath.Join(t.TempDir(), "engine.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// integrationService is an integration service by the contract of RFC §18:
// it checks the engine's JWT by its JWKS and the headers, answers with the
// status status() and, if it accepted the request, with the command reply
// on behalf of the system with a token for every tenant.
type integrationService struct {
	t      *testing.T
	system string
	engine *string // the engine address: known after the start
	token  string  // the system JWT: tenant *, the system role
	status func() int
	reply  func(tenant string, body map[string]any) (path, args string)

	mu       sync.Mutex
	verifier *kindtest.TokenVerifier
	attempts []int       // X-Reasonr-Attempt in order
	got      []time.Time // the moments of accepted requests
	replied  sync.WaitGroup
}

func (s *integrationService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.verifier == nil {
		s.verifier = kindtest.NewTokenVerifier(*s.engine+"/.well-known/jwks.json", "reasonr-test", s.system)
	}
	v := s.verifier
	s.mu.Unlock()
	h := r.Header
	claims, err := v.Verify(r.Context(), h.Get("Authorization"))
	tenant, key := h.Get("X-Reasonr-Tenant"), h.Get("Idempotency-Key")
	if err != nil || claims["tenant"] != tenant || claims["jti"] != key || tenant == "" || key == "" {
		s.t.Errorf("%s: the engine's JWT %v, %v; tenant %q, key %q", s.system, claims, err, tenant, key)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	attempt, _ := strconv.Atoi(h.Get("X-Reasonr-Attempt"))
	_, deadlineErr := time.Parse(time.RFC3339Nano, h.Get("X-Reasonr-Deadline"))
	var body map[string]any
	b, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(b, &body); err != nil || attempt < 1 || body["timeout"] != nil ||
		(s.system == "Matching") != (deadlineErr == nil) {
		s.t.Errorf("%s: attempt %d, deadline %q, body %s", s.system, attempt, h.Get("X-Reasonr-Deadline"), b)
	}
	s.mu.Lock()
	s.attempts = append(s.attempts, attempt)
	code := s.status()
	if code/100 == 2 {
		s.got = append(s.got, time.Now())
	}
	s.mu.Unlock()
	w.WriteHeader(code)
	if code/100 != 2 {
		return
	}
	path, args := s.reply(tenant, body)
	s.replied.Add(1)
	go func() { // the system answers later, with a separate engine API call
		defer s.replied.Done()
		req, _ := http.NewRequest("POST", *s.engine+path, strings.NewReader(args))
		req.Header.Set("Authorization", "Bearer "+s.token)
		req.Header.Set("X-Reasonr-Tenant", tenant)
		req.Header.Set("Idempotency-Key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			s.t.Errorf("%s: answer %s: %v", s.system, path, err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			out, _ := io.ReadAll(resp.Body)
			s.t.Errorf("%s: answer %s in %s: %d %s", s.system, path, tenant, resp.StatusCode, out)
		}
	}()
}

func (s *integrationService) snapshot() (attempts []int, got []time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.attempts...), append([]time.Time(nil), s.got...)
}

// TestIntegrationsContract is a Go test of the end-to-end scenario (RFC §18)
// on PostgreSQL: the services check the engine's JWT by JWKS and answer
// with commands with a system JWT for every tenant in two tenants; an
// unavailable payment service does not delay the matching requests; after
// an engine restart the postponed request is delivered. With
// REASONR_TEST_KAFKA — also the Kafka bus: the order events in order,
// those published after the restart included, the notifications in both
// tenants, a personal argument is null.
func TestIntegrationsContract(t *testing.T) {
	const secret = "idp-secret"
	sign := func(claims map[string]any) string {
		tok, err := kindtest.SignToken(claims, []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	var engine string
	const (
		c1 = "00000000-0000-4000-8000-0000000000c1"
		d1 = "00000000-0000-4000-8000-0000000000d1"
		o1 = "00000000-0000-4000-8000-0000000000a1"
		o2 = "00000000-0000-4000-8000-0000000000a2"
	)
	matching := &integrationService{t: t, system: "Matching", engine: &engine, status: func() int { return http.StatusAccepted },
		token: sign(map[string]any{"tid": "*", "roles": []any{"matching"}}),
		reply: func(tenant string, body map[string]any) (string, string) {
			if tenant == "default" { // the default tenant has a driver
				return "/api/Trip/" + body["tripId"].(string) + "/DriverFound", `{"driverId":"` + d1 + `"}`
			}
			return "/api/Trip/" + body["tripId"].(string) + "/NoDriverFound", ``
		}}
	var paymentsUp atomic.Bool
	payments := &integrationService{t: t, system: "Payments", engine: &engine,
		token: sign(map[string]any{"tid": "*", "roles": []any{"payments"}}),
		status: func() int {
			if paymentsUp.Load() {
				return http.StatusOK
			}
			return http.StatusServiceUnavailable
		},
		reply: func(_ string, body map[string]any) (string, string) {
			return "/api/Order/" + body["paymentId"].(string) + "/PaymentCaptured", `{"transactionId":"tx-1"}`
		}}
	ms, ps := httptest.NewServer(matching), httptest.NewServer(payments)
	defer ms.Close()
	defer ps.Close()
	kafka, prefix, bus := os.Getenv("REASONR_TEST_KAFKA"), fmt.Sprintf("contract-%d", time.Now().UnixNano()), ""
	if kafka != "" { // the bus: events from the event store and notifications
		bus = fmt.Sprintf("events: main\nbus: { type: kafka, brokers: [%s], topic: \"%s.{kind}.{type}\", notifications: true, create_topics: { partitions: 1 } }\n", kafka, prefix)
	}
	cfg, _ := pgSetupWith(t, "  default: {}\n  acme-prod: { extension: acme }", bus+fmt.Sprintf(`
integrations:
  auth: { key_file: %q, kid: k1, issuer: reasonr-test }
  workers: 8
  Matching: { type: http, url: %q }
  Payments: { type: http, url: %q }
auth:
  - type: jwt
    secret: %q
    tenant: { claim: tid, any: "*" }
    actor:  { claim: sub, type: { claim: actor_type } }
    roles:  { claim: roles }
`, engineKey(t), ms.URL, ps.URL, secret))
	model := kindtest.PublishedModel(t, "taxi", "Ordering.Customer.*", "Ordering.Order.*", "Dispatch.Driver.*")
	if kafka != "" { // migrate creates the topics by create_topics
		deleteTopicsLater(t, kafka, slices.Sorted(maps.Keys(listTopics(t, "--config", cfg, "--model", model))))
	}
	var log kindtest.Buffer
	if code := reasonrd.Run(context.Background(), []string{"migrate", "--config", cfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("migrate: %d\n%s", code, log.String())
	}
	var stop func()
	engine, stop = server(t, "--config", cfg, "--model", model)
	customer := func(tenant string) string {
		return "Bearer " + sign(map[string]any{"tid": tenant, "sub": c1, "actor_type": "Customer"})
	}
	driver := "Bearer " + sign(map[string]any{"sub": d1, "actor_type": "Driver"})
	admin := "Bearer " + sign(map[string]any{"roles": []any{"admin"}})
	must := func(code int, body string) string {
		t.Helper()
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		return body
	}
	waitStatus := func(tenant, order, status string) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			body := must(call(t, engine, "GET", "/api/Order/Card?orderId="+order, customer(tenant), ``))
			if strings.Contains(body, `"status":"`+status+`"`) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("order %s in %s: want %s, %s", order, tenant, status, body)
			}
		}
	}
	ride := func(order string) string {
		return `{"orderId":"` + order + `","orderRoute":{"from":{"lat":55.75,"lon":37.62},"to":{"lat":55.75,"lon":37.62},"distanceKm":3},"requestedClass":"economy"}`
	}
	if code, body := call(t, engine, "GET", "/.well-known/jwks.json", "", ""); code != 200 || !strings.Contains(body, `"kid":"k1"`) {
		t.Fatalf("JWKS: %d %s", code, body)
	}

	// Tenant default: a ride up to the charge; the payment service is unavailable.
	must(call(t, engine, "POST", "/api/Driver/"+d1+"/Register", admin,
		`{"driverName":"John","driverCar":{"plate":"A001AA77","model":"Kia Rio","carClass":"economy"}}`))
	must(call(t, engine, "POST", "/api/Driver/"+d1+"/GoOnline", driver, ``))
	must(call(t, engine, "POST", "/api/Customer/"+c1+"/SignUp", customer("default"), `{"phoneNumber":"+79990000000"}`))
	must(call(t, engine, "POST", "/api/Customer/"+c1+"/OrderTaxi", customer("default"), ride(o1)))
	waitStatus("default", o1, "offered") // Matching answered DriverFound in tenant default
	must(call(t, engine, "POST", "/api/Driver/"+d1+"/Accept", driver, ``))
	must(call(t, engine, "POST", "/api/Driver/"+d1+"/FinishRide", driver, ``))
	waitStatus("default", o1, "completed")
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if a, _ := payments.snapshot(); len(a) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no retries of the request to the unavailable payment service")
		}
	}

	// Tenant acme-prod: the matching request is delivered at once although
	// the payment request is retried.
	must(call(t, engine, "POST", "/api/Customer/"+c1+"/SignUp", customer("acme-prod"), `{"phoneNumber":"+79990000001"}`))
	placed := time.Now()
	must(call(t, engine, "POST", "/api/Customer/"+c1+"/OrderTaxi", customer("acme-prod"), ride(o2)))
	waitStatus("acme-prod", o2, "noDrivers") // Matching answered NoDriverFound in tenant acme-prod
	if _, got := matching.snapshot(); len(got) != 2 || got[1].Sub(placed) > 2*time.Second {
		t.Fatalf("the acme-prod matching request: %d delivered, latency %v", len(got), got[len(got)-1].Sub(placed))
	}
	if body := must(call(t, engine, "GET", "/api/Order/Card?orderId="+o1, customer("default"), ``)); !strings.Contains(body, `"status":"completed"`) {
		t.Fatalf("the acme-prod answer landed in default: %s", body)
	}

	// A restart: a new instance delivers the postponed payment request.
	stop()
	paymentsUp.Store(true)
	engine, stop = server(t, "--config", cfg, "--model", model)
	defer stop()
	waitStatus("default", o1, "paid")
	attempts, got := payments.snapshot()
	if len(got) != 1 || attempts[len(attempts)-1] != len(attempts) {
		t.Fatalf("payment attempts %v, %d accepted", attempts, len(got))
	}
	matching.replied.Wait()
	payments.replied.Wait()
	if kafka != "" {
		checkContractBus(t, kafka, prefix, c1, o1)
	}
}

// checkContractBus checks the bus of the TestIntegrationsContract scenario:
// the events of the default order in order (repeats after the restart are
// dropped by ce_id), the notifications to the customer in both tenants,
// the personal argument of signedUp is null.
func checkContractBus(t *testing.T, addr, prefix, c1, o1 string) {
	seen := map[string]bool{}
	var orders, notes, signups []*kgo.Record
	kafkaRead(t, addr, func(rs []*kgo.Record) bool {
		for _, r := range rs {
			id := header(r, "ce_id")
			if seen[id] {
				continue
			}
			seen[id] = true
			switch {
			case r.Topic == prefix+".event.Ordering.Order" && header(r, "ce_tenant") == "default" && string(r.Key) == o1:
				orders = append(orders, r)
			case r.Topic == prefix+".notification.Ordering.Order":
				notes = append(notes, r)
			case header(r, "ce_type") == "Ordering.Customer.signedUp":
				signups = append(signups, r)
			}
		}
		return len(orders) > 0 && header(orders[len(orders)-1], "ce_type") == "Ordering.Order.paymentReceived" &&
			len(signups) == 2 && len(notes) >= 5
	}, prefix+".event.Ordering.Order", prefix+".event.Ordering.Customer", prefix+".notification.Ordering.Order")
	var types []string
	for _, r := range orders {
		types = append(types, header(r, "ce_type"))
	}
	want := []string{"Ordering.Order.placed", "Ordering.Order.offerPending", "Ordering.Order.driverConfirmed", "Ordering.Order.rideFinished", "Ordering.Order.paymentReceived"}
	if !slices.Equal(types, want) {
		t.Errorf("the events of order %s: %v, want %v\n%s", o1, types, want, describe(orders))
	}
	for _, r := range signups { // jsonb::text — with spaces
		var body map[string]any
		if err := json.Unmarshal(r.Value, &body); err != nil || len(body) != 1 || body["phoneNumber"] != nil || string(r.Key) != c1 {
			t.Errorf("signedUp in %s: key %s, body %s", header(r, "ce_tenant"), r.Key, r.Value)
		}
	}
	var got []string
	for _, r := range notes {
		got = append(got, header(r, "ce_tenant")+" "+header(r, "ce_type")+" "+string(r.Key))
	}
	for _, n := range []string{"default Ordering.Order.orderPlaced " + c1, "default Ordering.Order.driverOnTheWay " + c1, "default Ordering.Order.receipt " + c1,
		"acme-prod Ordering.Order.orderPlaced " + c1, "acme-prod Ordering.Order.noDriversAvailable " + c1} {
		if !slices.Contains(got, n) {
			t.Errorf("no notification %s: %v", n, got)
		}
	}
}
