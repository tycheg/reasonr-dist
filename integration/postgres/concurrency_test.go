package postgres_test

import (
	"context"
	"sync"
	"testing"

	reasonr "github.com/tycheg/reasonr-compiler"
	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	postgres "github.com/tycheg/reasonr-postgres/src"
)

// TestConcurrentCommands: commands of one entity from many goroutines —
// version conflicts are retried, and no command is lost.
func TestConcurrentCommands(t *testing.T) {
	c := catalog(kindtest.Machine(t))
	s := newStore(t, c, postgres.Options{})
	b := putBox(t, s, c, kindtest.T1)
	k := newKernel(t, s, c)
	sc, _ := c.Schema(kindtest.T1)
	box := sc.Lookup("Box")
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := reasonr.NewArena()
			res, err := k.Command(context.Background(), &kind.CommandRequest{Tenant: kindtest.T1, Call: reasonr.CommandCall{
				Entity: box.Ref, ID: b, Command: box.Method("touch").Ref, Args: a.Record(0), Arena: a,
				Caller: reasonr.Caller{Kind: reasonr.CallerTimer},
			}})
			if err == nil {
				res.Release()
			}
			errs <- err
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
	st, v, _, err := s.Load(context.Background(), kindtest.T1, a, box.Ref, b)
	if err != nil || v != n+1 || a.Fields(st)[box.Field("touches").Ref].Int() != n {
		t.Fatalf("version %d, touches %d: %v", v, a.Fields(st)[box.Field("touches").Ref].Int(), err)
	}
}
