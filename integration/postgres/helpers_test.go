package postgres_test

import (
	"context"
	"testing"
	"time"

	reasonr "github.com/tycheg/reasonr-compiler"
	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	"github.com/tycheg/reasonr-engine/port"
)

// catalog is the conformance test catalog: both tenants with the model m.
func catalog(m *reasonr.Model) kind.Programs {
	p := kindtest.NewPrograms()
	p.Set("t1", m)
	p.Set("t2", m)
	return p
}

// newKernel is a kernel on the store s.
func newKernel(t *testing.T, s kindtest.RowStore, c kind.Programs) kind.Kernel {
	k, err := kindtest.NewKernel(kind.KernelConfig{Programs: c, Store: s, Timers: s,
		Clock: fixedClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type fixedClock time.Time

func (c fixedClock) Now(port.Tenant) time.Time { return time.Time(c) }

// putBox runs Box.Put on a new box of the tenant and returns its id.
func putBox(t *testing.T, s kindtest.RowStore, c kind.Programs, tenant port.Tenant) reasonr.Value {
	t.Helper()
	k := newKernel(t, s, c)
	sc, _ := c.Schema(tenant)
	box := sc.Lookup("Box")
	b, err := k.NewID(context.Background(), tenant, box.Ref)
	if err != nil {
		t.Fatal(err)
	}
	a := reasonr.NewArena()
	res, err := k.Command(context.Background(), &kind.CommandRequest{Tenant: tenant, Call: reasonr.CommandCall{
		Entity: box.Ref, ID: b, Command: box.Method("Put").Ref, Arena: a,
		Args:   a.Record(0, reasonr.Enum(sc.Lookup("Kind").Ref, 0), reasonr.Int(1), reasonr.None),
		Caller: reasonr.Caller{Kind: reasonr.CallerUser, Roles: []string{"admin"}},
	}})
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("Put: %v", err)
	}
	res.Release()
	return b
}
