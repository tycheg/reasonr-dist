package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
	reasonrd "github.com/tycheg/reasonr-engine/server"
)

const piiModel = `role admin

actor Person
  id uuid
  @sensitive phone string?

  @unique(phoneTaken)
  index byPhone(phone)

  command(admin) Register(@sensitive newPhone string)
    registered(newPhone: newPhone)

  command(admin) Forget()
    forget(id)
    forgotten()

  event registered(@sensitive newPhone string?)
    phone = newPhone

  event forgotten()

  error phoneTaken
`

// TestPIIReplay: the main database is restored from a backup made before a
// forget — reasonrd sensitive replay by the forget journal in a separate database
// destroys the key of the forgotten one again and frees their number (RFC §20.3).
func TestPIIReplay(t *testing.T) {
	cfg, mainDSN := pgSetup(t, "  default: {}")
	model := t.TempDir()
	if err := os.WriteFile(filepath.Join(model, "person.rr"), []byte(piiModel), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := pgx.Connect(ctx, mainDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var schema string
	if err := db.QueryRow(ctx, "select current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	const (
		p1, p2, p3, p4 = "00000000-0000-4000-8000-0000000000e1", "00000000-0000-4000-8000-0000000000e2",
			"00000000-0000-4000-8000-0000000000e3", "00000000-0000-4000-8000-0000000000e4"
		phone1, phone2 = "+79990000001", "+79990000002"
	)
	register := func(base, id, phone string) (int, string) {
		return call(t, base, "POST", "/api/Person/"+id+"/Register", "Test role=admin", `{"newPhone":"`+phone+`"}`)
	}
	base, stop := server(t, "--config", cfg, "--model", model, "--test")
	for _, r := range [][2]string{{p1, phone1}, {p2, phone2}} {
		if code, body := register(base, r[0], r[1]); code != 200 {
			t.Fatalf("Register: %d %s", code, body)
		}
	}
	// A backup of the main database is a copy of all its tables.
	tables := func() []string {
		rows, err := db.Query(ctx, "select table_name from information_schema.tables where table_schema = $1", schema)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	bak := schema + "_bak"
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec("create schema " + bak)
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), "drop schema "+bak+" cascade") })
	for _, tb := range tables() {
		exec("create table " + bak + "." + tb + " as table " + schema + "." + tb)
	}
	backupAt := time.Now().UTC()
	if code, body := call(t, base, "POST", "/api/Person/"+p1+"/Forget", "Test role=admin", ``); code != 200 {
		t.Fatalf("Forget: %d %s", code, body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for n := 0; n == 0; {
		if err := db.QueryRow(ctx, "select count(*) from "+schema+"_audit.rt_forget_log").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the forget journal is not written")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()

	// Restoring from the backup: the forgotten one is readable again.
	for _, tb := range tables() {
		exec("delete from " + schema + "." + tb)
		exec("insert into " + schema + "." + tb + " select * from " + bak + "." + tb)
	}
	alive := func(id string) bool {
		t.Helper()
		var w []byte
		err := db.QueryRow(ctx, "select wrapped from rt_subject_keys where subject = $1", `"`+id+`"`).Scan(&w)
		if err != nil {
			t.Fatal(err)
		}
		return w != nil
	}
	if !alive(p1) {
		t.Fatal("a backup without the key of the forgotten one: the restore is not reproduced")
	}
	var log kindtest.Buffer
	args := []string{"sensitive", "replay", "--config", cfg, "--model", model, "--since", backupAt.Format(time.RFC3339Nano)}
	if code := reasonrd.Run(ctx, args, os.Stdout, &log); code != 0 {
		t.Fatalf("sensitive replay: %d\n%s", code, log.String())
	}
	if alive(p1) || !alive(p2) {
		t.Errorf("after replay: the key of the forgotten one is alive %v, the key of the other is alive %v", alive(p1), alive(p2))
	}
	base, stop = server(t, "--config", cfg, "--model", model, "--test")
	defer stop()
	if code, body := register(base, p3, phone1); code != 200 {
		t.Errorf("the number of the forgotten one is not freed: %d %s", code, body)
	}
	if code, body := register(base, p4, phone2); code != 422 || !strings.Contains(body, "phoneTaken") {
		t.Errorf("the number of the other one is freed: %d %s", code, body)
	}
	if code := reasonrd.Run(ctx, []string{"sensitive", "replay", "--config", cfg, "--model", model}, os.Stdout, &log); code != 2 {
		t.Errorf("replay without --since: %d", code)
	}
}

// TestPIIRotate: reasonrd sensitive rotate --from rewraps the tenant keys with a
// new master key: a server with it works with the previous data, one with
// the previous key no longer does.
func TestPIIRotate(t *testing.T) {
	oldCfg, _ := pgSetup(t, "  default: {}")
	src, err := os.ReadFile(oldCfg)
	if err != nil {
		t.Fatal(err)
	}
	newCfg := filepath.Join(t.TempDir(), "engine.yaml")
	next := strings.Replace(string(src), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", 1)
	if err := os.WriteFile(newCfg, []byte(next), 0o644); err != nil {
		t.Fatal(err)
	}
	model := t.TempDir()
	if err := os.WriteFile(filepath.Join(model, "person.rr"), []byte(piiModel), 0o644); err != nil {
		t.Fatal(err)
	}
	register := func(cfg, id, phone string) int {
		t.Helper()
		base, stop := server(t, "--config", cfg, "--model", model, "--test", "--roles", "api")
		defer stop()
		code, _ := call(t, base, "POST", "/api/Person/"+id+"/Register", "Test role=admin", `{"newPhone":"`+phone+`"}`)
		return code
	}
	if code := register(oldCfg, "00000000-0000-4000-8000-0000000000f1", "+79990000001"); code != 200 {
		t.Fatalf("Register: %d", code)
	}
	if code := register(newCfg, "00000000-0000-4000-8000-0000000000f2", "+79990000002"); code != 500 {
		t.Fatalf("the new master key before the rotation: %d", code)
	}
	var log kindtest.Buffer
	if code := reasonrd.Run(context.Background(), []string{"sensitive", "rotate", "--config", newCfg, "--from", oldCfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("sensitive rotate: %d\n%s", code, log.String())
	}
	if code := register(newCfg, "00000000-0000-4000-8000-0000000000f2", "+79990000002"); code != 200 {
		t.Errorf("the new master key after the rotation: %d", code)
	}
	if code := register(newCfg, "00000000-0000-4000-8000-0000000000f3", "+79990000001"); code != 422 {
		t.Errorf("the blind index of the previous data after the rotation: %d", code)
	}
	if code := register(oldCfg, "00000000-0000-4000-8000-0000000000f4", "+79990000004"); code != 500 {
		t.Errorf("the previous master key after the rotation: %d", code)
	}
}
