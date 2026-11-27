package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestLoadRequests measures the delivery of external requests (RFC §18) on
// PostgreSQL, model testdata/burst:
//
//  1. Throughput: an instance with the api role builds a queue of
//     REASONR_LOAD_REQUESTS (50,000) Fast requests, then an instance with
//     the dispatch role (integrations.workers: 64) sends them to a service
//     that answers at once; the rate is from the first arrival to the last.
//  2. Isolation: a stream of REASONR_LOAD_RATE (200) commands per second,
//     each sending a request to Fast and to Slow; the Fast latency — from
//     the start of the command to the arrival at the service — when Slow
//     answers at once (ok), answers 503 (fail) and does not answer until
//     the transport timeout of 10 s (hang).
//
// Running:
//
//	REASONR_TEST_POSTGRES=… REASONR_LOAD=15s (cd cmd/reasonrd && go test ./e2e -run TestLoadRequests -v)
func TestLoadRequests(t *testing.T) {
	dur, err := time.ParseDuration(os.Getenv("REASONR_LOAD"))
	if err != nil {
		t.Skip("REASONR_LOAD is not set (for example, 15s)")
	}
	total, rate := 50000, 200
	fmt.Sscan(os.Getenv("REASONR_LOAD_REQUESTS"), &total)
	fmt.Sscan(os.Getenv("REASONR_LOAD_RATE"), &rate)

	t.Run("throughput", func(t *testing.T) {
		svc := newBurstService("ok")
		cfg, model := svc.engine(t)
		base, stop := server(t, "--config", cfg, "--model", model, "--test", "--roles", "api")
		const per = 100 // requests per command
		var next atomic.Int64
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					k := int(next.Add(per)) - per
					if k >= total {
						return
					}
					svc.batch(t, base, k, min(per, total-k), false)
				}
			}()
		}
		wg.Wait()
		stop()
		start := time.Now()
		_, stop = server(t, "--config", cfg, "--model", model, "--test", "--roles", "api,dispatch")
		defer stop()
		got := svc.wait(total, time.Minute)
		first, last := svc.span()
		t.Logf("%d of %d requests: %.0f/s from the first arrival to the last (%s), the first one %s after the start",
			got, total, float64(got-1)/last.Sub(first).Seconds(), last.Sub(first).Round(time.Millisecond), first.Sub(start).Round(time.Millisecond))
		if got != total {
			t.Errorf("delivered %d of %d", got, total)
		}
	})

	for _, mode := range []string{"ok", "fail", "hang"} {
		t.Run("isolation/"+mode, func(t *testing.T) {
			svc := newBurstService(mode)
			defer close(svc.quit)
			cfg, model := svc.engine(t)
			base, stop := server(t, "--config", cfg, "--model", model, "--test")
			defer stop()
			tick := time.NewTicker(time.Second / time.Duration(rate))
			defer tick.Stop()
			var wg sync.WaitGroup
			n := 0
			for end := time.Now().Add(dur); time.Now().Before(end); n++ {
				<-tick.C
				wg.Add(1)
				go func(k int) {
					defer wg.Done()
					svc.batch(t, base, k, 1, true)
				}(n)
			}
			wg.Wait()
			got := svc.wait(n, 15*time.Second)
			t.Logf("Slow %s: %d commands/s, Fast delivered %d of %d; %s", mode, rate, got, n, latencies("Fast latency", svc.latencies()))
			switch {
			case mode == "hang":
				// A hung system takes every send for the transport timeout:
				// a fast answer is a requirement for the integration
				// service (RFC §18), the measurement only shows the price.
			case got != n:
				t.Errorf("Fast delivered %d of %d", got, n)
			}
		})
	}
}

// burstService is the Fast and Slow services of the model testdata/burst:
// Fast answers at once and records the arrivals, Slow by the mode slow (ok, fail, hang).
type burstService struct {
	slow string
	quit chan struct{} // releases the hung Slow responses

	mu          sync.Mutex
	sent        map[int]time.Time // request number → the start of the command
	seen        map[int]bool
	got         []time.Duration
	first, last time.Time
}

func newBurstService(slow string) *burstService {
	return &burstService{slow: slow, quit: make(chan struct{}), sent: map[int]time.Time{}, seen: map[int]bool{}}
}

func (s *burstService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct{ N int }
	b, _ := io.ReadAll(r.Body)
	fmt.Sscanf(string(b), `{"n":%d}`, &body.N)
	if strings.HasPrefix(r.URL.Path, "/requests/Slow/") {
		switch s.slow {
		case "fail":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "hang":
			select {
			case <-r.Context().Done():
			case <-s.quit:
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	now := time.Now()
	s.mu.Lock()
	if !s.seen[body.N] {
		s.seen[body.N] = true
		if at, ok := s.sent[body.N]; ok {
			s.got = append(s.got, now.Sub(at))
		}
		if s.first.IsZero() {
			s.first = now
		}
		s.last = now
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// engine starts the service and writes the engine configuration on
// PostgreSQL with the Fast and Slow transports; it returns its path and the model path.
func (s *burstService) engine(t *testing.T) (cfg, model string) {
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	cfg, _ = pgSetupWith(t, "  default: {}", fmt.Sprintf(
		"integrations:\n  workers: 64\n  Fast: { type: http, url: %q }\n  Slow: { type: http, url: %q }\n", srv.URL, srv.URL))
	data, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, []byte(strings.Replace(string(data), " }\n  audit:", ", max_conns: 64 }\n  audit:", 1)), 0o644)
	return cfg, filepath.Join("testdata", "burst")
}

// batch is the command Batch.Send: Fast requests with the numbers
// from…from+n-1 and, if slow, as many Slow requests.
func (s *burstService) batch(t *testing.T, base string, from, n int, slow bool) {
	ns := make([]string, n)
	now := time.Now()
	s.mu.Lock()
	for i := range ns {
		ns[i] = fmt.Sprint(from + i)
		s.sent[from+i] = now
	}
	s.mu.Unlock()
	body := fmt.Sprintf(`{"ns":[%s],"alsoSlow":%t}`, strings.Join(ns, ","), slow)
	req, _ := http.NewRequest("POST", base+"/api/Batch/"+fmt.Sprintf("00000000-0000-4000-8000-%012d", from)+"/Send", strings.NewReader(body))
	req.Header.Set("Authorization", "Test role=admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("Send: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		out, _ := io.ReadAll(resp.Body)
		t.Errorf("Send: %d %s", resp.StatusCode, out)
	}
}

// wait waits for n Fast arrivals, but no longer than wait; it returns their number.
func (s *burstService) wait(n int, wait time.Duration) int {
	for end := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		s.mu.Lock()
		got := len(s.seen)
		s.mu.Unlock()
		if got >= n || time.Now().After(end) {
			return got
		}
	}
}

func (s *burstService) span() (first, last time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.first, s.last
}

func (s *burstService) latencies() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got
}

// latencies is a report line about the latencies ds: the count, p50, p99, the maximum.
func latencies(name string, ds []time.Duration) string {
	if len(ds) == 0 {
		return name + ": none"
	}
	slices.Sort(ds)
	q := func(p float64) time.Duration {
		return ds[min(len(ds)-1, int(float64(len(ds))*p))].Round(100 * time.Microsecond)
	}
	return fmt.Sprintf("%-12s p50 %-9s p99 %-9s max %-9s (%d)", name, q(0.5), q(0.99), ds[len(ds)-1].Round(100*time.Microsecond), len(ds))
}
