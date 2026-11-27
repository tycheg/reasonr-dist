package postgres_test

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	"github.com/tycheg/reasonr-engine/port"
	postgres "github.com/tycheg/reasonr-postgres/src"
)

// Tests on a live PostgreSQL: the address is REASONR_TEST_POSTGRES
// (postgres://user:pass@host:port/db); without it the tests are skipped.
// Each check works in its own database schema, which is dropped afterwards.

var schemaSeq atomic.Int64

// testKMS is the test master key: shared by the instances on one database.
var testKMS = kindtest.MemoryKMS()

func dsn(t testing.TB) string {
	d := os.Getenv("REASONR_TEST_POSTGRES")
	if d == "" {
		t.Skip("REASONR_TEST_POSTGRES is not set")
	}
	return d
}

// appRole is a role without superuser: RLS policies do not apply to a
// superuser.
const appRole = "reasonr_app"

// testPool returns a pool working in a new database schema; app — under a
// role without superuser privileges.
func testPool(t testing.TB, app bool) *pgxpool.Pool {
	ctx := context.Background()
	d := dsn(t)
	admin, err := pgxpool.New(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("t_%d_%d", time.Now().UnixNano()%1e9, schemaSeq.Add(1))
	if _, err := admin.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(d)
	if err != nil {
		t.Fatal(err)
	}
	if app {
		_, err := admin.Exec(ctx, `do $$ begin
			if not exists (select 1 from pg_roles where rolname = '`+appRole+`') then
				create role `+appRole+` login password 'app' nosuperuser nobypassrls;
			end if; end $$`)
		if err == nil {
			_, err = admin.Exec(ctx, "grant usage, create on schema "+schema+" to "+appRole)
		}
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.User, cfg.ConnConfig.Password = appRole, "app"
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "drop schema "+schema+" cascade")
		admin.Close()
	})
	return pool
}

// wrap is the row store s seen as model values with the test master key.
func wrap(s *postgres.Store, c kind.Catalog) kindtest.RowStore { return kindtest.Rows(s, c, testKMS) }

// raw is the PostgreSQL store under s.
func raw(s kindtest.RowStore) *postgres.Store { return s.Unwrap().(*postgres.Store) }

// newStore is a store with the schema of the conformance test model.
func newStore(t *testing.T, c kind.Catalog, opts postgres.Options) kindtest.RowStore {
	s := wrap(postgres.New(testPool(t, opts.RLS), opts), c)
	sc, err := c.Schema(kindtest.T1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureSchema(context.Background(), "base", sc, []port.Tenant{kindtest.T1, kindtest.T2}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestUnitStore(t *testing.T) {
	kindtest.RunUnitStore(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	})
}

func TestUnitStoreRLS(t *testing.T) {
	kindtest.RunUnitStore(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{RLS: true})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	})
}

func TestRequests(t *testing.T) {
	kindtest.RunRequests(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	})
}

func TestPersonal(t *testing.T) {
	kindtest.RunPersonal(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s, Dump: dump(t, s), Twin: wrap(postgres.New(raw(s).Pool(), postgres.Options{}), c),
			Separate: newStore(t, c, postgres.Options{}), KMS: testKMS}
	})
}

func TestPersonalRLS(t *testing.T) {
	kindtest.RunPersonal(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{RLS: true})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s, Dump: dump(t, s), Twin: wrap(postgres.New(raw(s).Pool(), postgres.Options{RLS: true}), c),
			Separate: newStore(t, c, postgres.Options{RLS: true}), KMS: testKMS}
	})
}

// dump returns a dump function: every row of every table of the test
// schema as text, as PostgreSQL stores them (bytea in hex).
func dump(t *testing.T, s kindtest.RowStore) func() []byte {
	return func() []byte {
		ctx := context.Background()
		rows, err := raw(s).Pool().Query(ctx, "select table_name from information_schema.tables where table_schema = current_schema()")
		if err != nil {
			t.Fatal(err)
		}
		var tables []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			tables = append(tables, n)
		}
		var out []byte
		for _, tb := range tables {
			tx, err := raw(s).Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// With RLS the rows are visible only with reasonr.tenant = '*'.
			var text string
			err = tx.QueryRow(ctx, "select coalesce(string_agg(t::text, E'\\n'), '') from "+pgx.Identifier{tb}.Sanitize()+
				" t, set_config('reasonr.tenant', '*', true)").Scan(&text)
			_ = tx.Rollback(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, text...)
		}
		return out
	}
}

func TestProjectionStore(t *testing.T) {
	kindtest.RunProjectionStore(t, func(t *testing.T, c kind.Catalog) kind.ProjectionStore {
		return newStore(t, c, postgres.Options{})
	})
}

func TestHub(t *testing.T) {
	kindtest.RunHub(t, func(t *testing.T) kind.NotificationHub {
		link := postgres.NewHub(testPool(t, false), nil)
		t.Cleanup(func() { _ = link.Close() })
		return kindtest.LinkHub(link)
	})
}

// TestEventStore: the event store ev_events is idempotent by position.
func TestEventStore(t *testing.T) {
	ctx := context.Background()
	c := catalog(kindtest.Machine(t))
	s := newStore(t, c, postgres.Options{})
	putBox(t, s, c, kindtest.T1)
	putBox(t, s, c, kindtest.T2)
	units, err := s.Read(ctx, 0, 0)
	if err != nil || len(units) != 2 {
		t.Fatalf("outbox: %d %v", len(units), err)
	}
	for range 2 {
		if err := s.Append(ctx, units); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var name string
	if err := raw(s).Pool().QueryRow(ctx, "select count(*), min(name) from ev_events").Scan(&n, &name); err != nil || n != 2 || name != "stored" {
		t.Fatalf("events %d (%s): %v", n, name, err)
	}
}

func TestEntitySink(t *testing.T) {
	kindtest.RunEntitySink(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	})
}

// TestStateTransfer: timers and counters from PostgreSQL to memory
// (between engine kinds) and back.
func TestStateTransfer(t *testing.T) {
	pg := func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c, postgres.Options{})
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	}
	mem := func(_ *testing.T, c kind.Catalog) kindtest.Stores {
		s := kindtest.MemoryStore(c)
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	}
	t.Run("postgres→memory", func(t *testing.T) { kindtest.RunStateTransfer(t, pg, mem) })
	t.Run("memory→postgres", func(t *testing.T) { kindtest.RunStateTransfer(t, mem, pg) })
}
