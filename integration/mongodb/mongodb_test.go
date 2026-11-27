package mongodb_test

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	reasonr "github.com/tycheg/reasonr-compiler"
	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	"github.com/tycheg/reasonr-engine/port"
	mongodb "github.com/tycheg/reasonr-mongodb/src"
)

// Tests on a live MongoDB (a replica set): the address is
// REASONR_TEST_MONGODB; without it the tests are skipped. Each check runs
// in its own database.

var dbSeq atomic.Int64

// testKMS is the test master key: shared by the instances on one database.
var testKMS = kindtest.MemoryKMS()

// wrap is the row store s seen as model values with the test master key.
func wrap(s *mongodb.Store, c kind.Catalog) kindtest.RowStore { return kindtest.Rows(s, c, testKMS) }

// raw is the MongoDB store under s.
func raw(s kindtest.RowStore) *mongodb.Store { return s.Unwrap().(*mongodb.Store) }

func testStore(t *testing.T, c kind.Catalog) kindtest.RowStore {
	uri := os.Getenv("REASONR_TEST_MONGODB")
	if uri == "" {
		t.Skip("REASONR_TEST_MONGODB is not set")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("t_%d_%d", time.Now().UnixNano()%1e9, dbSeq.Add(1))
	s := wrap(mongodb.New(client, name, mongodb.Options{Own: true}), c)
	t.Cleanup(func() {
		_ = client.Database(name).Drop(context.Background())
		_ = s.Close()
	})
	return s
}

func newStore(t *testing.T, c kind.Catalog) kindtest.RowStore {
	s := testStore(t, c)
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
		s := newStore(t, c)
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	})
}

func TestRequests(t *testing.T) {
	kindtest.RunRequests(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c)
		return kindtest.Stores{Unit: s, Timers: s, Effects: s}
	})
}

func TestPersonal(t *testing.T) {
	kindtest.RunPersonal(t, func(t *testing.T, c kind.Catalog) kindtest.Stores {
		s := newStore(t, c)
		twin := wrap(mongodb.New(raw(s).Database().Client(), raw(s).Database().Name(), mongodb.Options{}), c)
		return kindtest.Stores{Unit: s, Timers: s, Effects: s, Dump: dump(t, s), Twin: twin, Separate: newStore(t, c), KMS: testKMS}
	})
}

// dump returns a dump function: every document of every collection of the
// test database in BSON, as MongoDB stores them (strings as UTF-8).
func dump(t *testing.T, s kindtest.RowStore) func() []byte {
	return func() []byte {
		ctx := context.Background()
		names, err := raw(s).Database().ListCollectionNames(ctx, bson.D{})
		if err != nil {
			t.Fatal(err)
		}
		var out []byte
		for _, n := range names {
			cur, err := raw(s).Database().Collection(n).Find(ctx, bson.D{})
			if err != nil {
				t.Fatal(err)
			}
			for cur.Next(ctx) {
				out = append(out, cur.Current...)
			}
			if err := cur.Err(); err != nil {
				t.Fatal(err)
			}
			_ = cur.Close(ctx)
		}
		return out
	}
}

func TestProjectionStore(t *testing.T) {
	kindtest.RunProjectionStore(t, func(t *testing.T, c kind.Catalog) kind.ProjectionStore { return newStore(t, c) })
}

func catalog(t *testing.T) kind.Programs {
	p := kindtest.NewPrograms()
	p.Set(kindtest.T1, kindtest.Machine(t))
	p.Set(kindtest.T2, kindtest.Machine(t))
	return p
}

// TestScenarios: the acceptance tests of the RFC examples on the kernel with the MongoDB store.
func TestScenarios(t *testing.T) {
	if os.Getenv("REASONR_TEST_MONGODB") == "" {
		t.Skip("REASONR_TEST_MONGODB is not set")
	}
	for _, c := range []struct{ dir, tenant string }{{"taxi", ""}, {"taxi", "acme"}, {"bank", ""}} {
		t.Run(c.dir+c.tenant, func(t *testing.T) {
			m, err := reasonr.Build(kindtest.ModelDir(c.dir), reasonr.Options{Extension: c.tenant, Test: true})
			if err != nil {
				t.Fatalf("model: %v", err)
			}
			backend := func(cat kind.Catalog) kindtest.Backend {
				sc, err := cat.Schema(port.DefaultTenant)
				if err != nil {
					t.Fatal(err)
				}
				s := testStore(t, cat)
				if err := s.EnsureSchema(context.Background(), "base", sc, []port.Tenant{port.DefaultTenant}); err != nil {
					t.Fatal(err)
				}
				return s
			}
			tests, failed, text, err := kindtest.RunModelTests(context.Background(), m, backend)
			if err != nil {
				t.Fatal(err)
			}
			if tests == 0 || failed > 0 {
				t.Fatalf("tests %d, failed %d:\n%s", tests, failed, text)
			}
		})
	}
}

// TestConcurrentCommands: commands of one entity from many goroutines.
func TestConcurrentCommands(t *testing.T) {
	c := catalog(t)
	s := newStore(t, c)
	k, err := kindtest.NewKernel(kind.KernelConfig{Programs: c, Store: s, Timers: s, Clock: kindtest.NewClock(kindtest.StartTime)})
	if err != nil {
		t.Fatal(err)
	}
	sc, _ := c.Schema(kindtest.T1)
	box := sc.Lookup("Box")
	ctx := context.Background()
	b, _ := k.NewID(ctx, kindtest.T1, box.Ref)
	call := func(cmd string, args ...reasonr.Value) error {
		a := reasonr.NewArena()
		caller := reasonr.Caller{Kind: reasonr.CallerUser, Roles: []string{"admin"}}
		if cmd == "touch" {
			caller = reasonr.Caller{Kind: reasonr.CallerTimer} // a private command
		}
		res, err := k.Command(ctx, &kind.CommandRequest{Tenant: kindtest.T1, Call: reasonr.CommandCall{
			Entity: box.Ref, ID: b, Command: box.Method(cmd).Ref, Args: a.Record(0, args...), Arena: a, Caller: caller}})
		if err != nil {
			return err
		}
		defer res.Release()
		if len(res.Errors) > 0 {
			return fmt.Errorf("%s: %s", cmd, res.Errors[0].Name)
		}
		return nil
	}
	if err := call("Put", reasonr.Enum(sc.Lookup("Kind").Ref, 0), reasonr.Int(1), reasonr.None); err != nil {
		t.Fatal(err)
	}
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- call("touch")
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	a := reasonr.NewArena()
	st, v, _, err := s.Load(ctx, kindtest.T1, a, box.Ref, b)
	if err != nil || v != n+1 || a.Fields(st)[box.Field("touches").Ref].Int() != n {
		t.Fatalf("version %d: %v", v, err)
	}
	units, _ := s.Read(ctx, 0, 0)
	if len(units) != n+1 {
		t.Fatalf("outbox has %d units of work, want %d", len(units), n+1)
	}
	for i := 1; i < len(units); i++ {
		if units[i].Position <= units[i-1].Position {
			t.Fatalf("outbox positions do not increase: %d after %d", units[i].Position, units[i-1].Position)
		}
	}
}
