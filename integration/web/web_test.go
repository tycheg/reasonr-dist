package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
)

// TestTaxi: the taxi tests through the UI in a browser on a reasonrd --test
// server go through every place, and a spoiled place condition is caught
// (RFC §27.3). Chromium (reasonrd web install) and go to build reasonrd are
// needed.
func TestTaxi(t *testing.T) {
	if testing.Short() {
		t.Skip("a browser and a server build")
	}
	if err := probe(); err != nil {
		t.Skipf("no browser: %v (reasonrd web install)", err)
	}
	taxi := kindtest.ModelDir("taxi")
	bin := filepath.Join(t.TempDir(), "reasonrd")
	build := exec.Command("go", "build", "-o", bin, "github.com/tycheg/reasonr-dist/cmd/reasonrd")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building reasonrd: %v\n%s", err, b)
	}

	// Without --url reasonrd starts the server in its process; the test runs
	// are one through the API and one per web place.
	t.Run("model", func(t *testing.T) {
		// 30 s per page element: the full make check loads the machine, and
		// the demo and performance scenarios run many steps through the UI.
		out, errb, code := reasonrd(bin, "test", "--driver", "api,web", "--timeout", "30s", "--coverage", "ui", "--format", "json", taxi)
		var rep struct {
			Models []struct {
				Tenant         string
				Passed, Failed int
				Uncovered      []string
			}
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil || code != 0 || len(rep.Models) != 2 {
			t.Fatalf("code %d: %v\n%s\n%s", code, err, out.String(), errb.String())
		}
		for _, m := range rep.Models {
			if m.Failed != 0 || m.Passed == 0 || len(m.Uncovered) != 0 { // the taxi tests go through every place
				t.Errorf("%s: %+v", m.Tenant, m)
			}
		}
	})

	t.Run("spoiled condition", func(t *testing.T) {
		mut := filepath.Join(t.TempDir(), "taxi")
		copyDir(t, taxi, mut)
		t.Setenv("REASONR_MODULES", kindtest.Modules())
		admin := filepath.Join(mut, "contexts", "Ordering", "admin.rr")
		b, _ := os.ReadFile(admin)
		bad := strings.Replace(string(b), `label: "Edit", visible: status == searching`, `label: "Edit", visible: status == assigned`, 1)
		if bad == string(b) {
			t.Fatal("no condition of the Edit place in admin.rr")
		}
		if err := os.WriteFile(admin, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		url := serve(t, bin, mut)
		out, errb, code := reasonrd(bin, "test", "--driver", "web", "--url", url, "--run", "change the route", mut)
		if code != 1 || !strings.Contains(out.String(), "the action is not available in the UI") || !strings.Contains(out.String(), "the place is hidden") {
			t.Fatalf("code %d:\n%s\n%s", code, out.String(), errb.String())
		}
	})
}

// reasonrd runs the built binary: its output, errors and exit code.
func reasonrd(bin string, args ...string) (out, errb *bytes.Buffer, code int) {
	out, errb = &bytes.Buffer{}, &bytes.Buffer{}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = out, errb
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return out, errb, exit.ExitCode()
	} else if err != nil {
		errb.WriteString(err.Error())
		return out, errb, -1
	}
	return out, errb, 0
}

// probe checks that Playwright and Chromium are installed.
func probe() error {
	pw, err := playwright.Run(&playwright.RunOptions{Verbose: false})
	if err != nil {
		return err
	}
	defer func() { _ = pw.Stop() }()
	b, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{Headless: playwright.Bool(true)})
	if err != nil {
		return err
	}
	return b.Close()
}

// serve starts reasonrd --test with the model dir on a free port; ingress
// holds more settings of the HTTP ingress (YAML flow mapping entries).
func serve(t *testing.T, bin, dir string, ingress ...string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cfg := filepath.Join(t.TempDir(), "engine.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("ingress:\n  - { type: http, listen: %q%s }\n", addr, strings.Join(append([]string{""}, ingress...), ", "))), 0o644); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "--test", "--config", cfg, "--model", dir)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("reasonrd:\n%s", log.String())
		}
	})
	url := "http://" + addr
	for i := 0; ; i++ {
		resp, err := http.Get(url + "/ui/")
		if err == nil {
			resp.Body.Close()
			return url
		}
		if i == 100 {
			t.Fatalf("reasonrd did not start: %v\n%s", err, log.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
