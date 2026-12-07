package web_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
)

// TestPlatformUI: a platform's own UI build (testdata/ui: the standard
// catalog and its own Tag) goes the whole way without the pilot. The
// implementation interfaces come from the taxi model (reasonr-ui types), the
// implementation passes typecheck and its tests, the build has the manifest
// with Tag; engine check accepts the build and warns (C0016) when the
// manifest does not cover the catalog; the engine serves the build, and the
// web driver goes through every taxi place on it. Node.js with the build's
// packages installed (make ui: the web packages from npm), Chromium
// (reasonrd web install) and go are needed.
func TestPlatformUI(t *testing.T) {
	if testing.Short() {
		t.Skip("npm, a browser and server builds")
	}
	ui, err := filepath.Abs(filepath.Join("testdata", "ui"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("no npm")
	}
	if _, err := os.Stat(filepath.Join(ui, "node_modules", "@tycheg", "reasonr-vite")); err != nil {
		t.Skip("the packages of the UI build are not installed (make ui)")
	}
	if err := probe(); err != nil {
		t.Skipf("no browser: %v (reasonrd web install)", err)
	}
	bin := t.TempDir()
	for _, b := range [][]string{
		{"-o", filepath.Join(bin, "reasonr"), "github.com/tycheg/reasonr-compiler/cmd/reasonr"},
		{"-o", filepath.Join(bin, "reasonrd"), "github.com/tycheg/reasonr-dist/cmd/reasonrd"},
	} {
		if out, err := exec.Command("go", append([]string{"build"}, b...)...).CombinedOutput(); err != nil {
			t.Fatalf("go build %v: %v\n%s", b, err, out)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REASONR_TAXI", kindtest.ModelDir("taxi")) // the model of reasonr-ui types

	// The build: the interfaces from the model, the check of the
	// implementation against them, its tests, dist with the manifest.
	types := filepath.Join(ui, "types", "index.ts")
	os.RemoveAll(filepath.Dir(types))
	for _, script := range []string{"types", "typecheck", "test", "build"} {
		cmd := exec.Command("npm", "run", "--silent", script)
		cmd.Dir = ui
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("npm run %s: %v\n%s", script, err, out)
		}
	}
	if b, err := os.ReadFile(types); err != nil || !bytes.Contains(b, []byte("export interface TagProps<E extends string>")) {
		t.Fatalf("reasonr-ui types: %v\n%s", err, b)
	}
	dist := filepath.Join(ui, "dist")
	manifest, err := os.ReadFile(filepath.Join(dist, "reasonr-ui.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Std        bool
		Primitives []string
	}
	if err := json.Unmarshal(manifest, &m); err != nil || !m.Std || len(m.Primitives) != 1 || m.Primitives[0] != "Tag" {
		t.Fatalf("reasonr-ui.json: %v\n%s", err, manifest)
	}

	// engine check: the build covers every primitive of the taxi web apps;
	// a manifest without the standard catalog does not (C0016).
	taxi := kindtest.ModelDir("taxi")
	check := func(dir string) string {
		cfg := filepath.Join(t.TempDir(), "engine.yaml")
		if err := os.WriteFile(cfg, []byte(fmt.Sprintf("ingress:\n  - { type: http, listen: \":0\", ui: { dir: %q } }\n", dir)), 0o644); err != nil {
			t.Fatal(err)
		}
		out, _ := exec.Command(filepath.Join(bin, "reasonrd"), "check", "--config", cfg, taxi).CombinedOutput()
		return string(out)
	}
	// The configuration has only the ingress: the other diagnostics (no
	// KMS, no integration transport) are not about the build.
	if out := check(dist); strings.Contains(out, "C0016") || !strings.Contains(out, "C0007") {
		t.Fatalf("engine check of the build:\n%s", out)
	}
	partial := t.TempDir()
	copyDir(t, dist, partial)
	if err := os.WriteFile(filepath.Join(partial, "reasonr-ui.json"), []byte(`{"std": false, "primitives": ["Tag"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := check(partial); !strings.Contains(out, "C0016") {
		t.Fatalf("engine check of a build without the catalog has no C0016:\n%s", out)
	}

	// The engine serves the build, and the web driver goes through every
	// place of the taxi apps on it.
	url := serve(t, filepath.Join(bin, "reasonrd"), taxi, fmt.Sprintf("ui: { dir: %q }", dist))
	for path, want := range map[string]string{"/ui/reasonr-ui.json": filepath.Join(dist, "reasonr-ui.json"), "/ui/": filepath.Join(dist, "index.html")} {
		resp, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		b, _ := os.ReadFile(want)
		if resp.StatusCode != http.StatusOK || !bytes.Equal(got, b) {
			t.Fatalf("GET %s: %d, not the build's %s\n%s", path, resp.StatusCode, filepath.Base(want), got)
		}
	}
	out, errb, code := reasonrd(filepath.Join(bin, "reasonrd"), "test", "--driver", "web", "--url", url, "--timeout", "30s", "--coverage", "ui", "--format", "json", taxi)
	var rep struct {
		Models []struct {
			Tenant         string
			Passed, Failed int
			Uncovered      []string
		}
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || code != 0 || len(rep.Models) == 0 {
		t.Fatalf("code %d: %v\n%s\n%s", code, err, out.String(), errb.String())
	}
	for _, m := range rep.Models {
		if m.Failed != 0 || m.Passed == 0 || len(m.Uncovered) != 0 {
			t.Errorf("%s: %+v", m.Tenant, m)
		}
	}
}
