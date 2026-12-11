package mongodb_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	reasonr "github.com/tycheg/reasonr-compiler"
	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	"github.com/tycheg/reasonr-engine/port"
	mongodb "github.com/tycheg/reasonr-mongodb/src"
)

const itemV1 = "role admin\n\naggregate Item\n  id string\n  code string\n  qty int\n\n  command(admin) Put(itemCode string, itemQty int)\n    put(itemCode: itemCode, itemQty: itemQty)\n\n  event put(itemCode string, itemQty int)\n    code = itemCode\n    qty = itemQty\n"

const itemV2 = "role admin\n\naggregate Item\n  id string\n  @was(code) sku string\n  qty int\n  note string = \"—\"\n\n  @unique(skuTaken)\n  index bySku(sku)\n  index byQty(qty)\n\n  command(admin) Put(itemCode string, itemQty int)\n    put(itemCode: itemCode, itemQty: itemQty)\n\n  event put(itemCode string, itemQty int)\n    sku = itemCode\n    qty = itemQty\n\n  error skuTaken(sku string)\n"

func compile(t *testing.T, src string) *reasonr.Model {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "item.rr"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	mach, err := reasonr.Build(dir, reasonr.Options{Test: true})
	if err != nil {
		t.Fatal(err)
	}
	return mach
}

// itemStore is a store in the same database with the model m for the tenant t1.
func itemStore(t *testing.T, base kindtest.RowStore, m *reasonr.Model) (kindtest.RowStore, kind.Kernel) {
	p := kindtest.NewPrograms()
	p.Set("t1", m)
	s := wrap(mongodb.New(raw(base).Database().Client(), raw(base).Database().Name(), mongodb.Options{}), p)
	if err := s.EnsureSchema(context.Background(), "base", m.Schema(), []port.Tenant{"t1"}); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	k, err := kindtest.NewKernel(kind.KernelConfig{Programs: p, Store: s, Timers: s, Clock: kindtest.NewClock(kindtest.DefaultNow)})
	if err != nil {
		t.Fatal(err)
	}
	return s, k
}

func put(t *testing.T, k kind.Kernel, s *reasonr.Schema, id, code string, qty int64) []string {
	item := s.Lookup("Item")
	a := reasonr.NewArena()
	res, err := k.Command(context.Background(), &kind.CommandRequest{Tenant: "t1", Call: reasonr.CommandCall{
		Entity: item.Ref, ID: a.ID(item.Ref, a.String(id)), Command: item.Method("Put").Ref, Arena: a,
		Args: a.Record(0, a.String(code), reasonr.Int(qty)), Caller: reasonr.Caller{Kind: reasonr.CallerUser, Roles: []string{"admin"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	var names []string
	for _, be := range res.Errors {
		names = append(names, be.Name)
	}
	return names
}

// TestMigrations: was, a new field, new indexes with recomputed keys, a
// unique index with duplicates.
func TestMigrations(t *testing.T) {
	ctx := context.Background()
	base := testStore(t, kindtest.NewPrograms())
	v1 := compile(t, itemV1)
	_, k1 := itemStore(t, base, v1)
	put(t, k1, v1.Schema(), "a", "A-1", 5)
	put(t, k1, v1.Schema(), "b", "B-1", 3)
	v2 := compile(t, itemV2)
	s2, k2 := itemStore(t, base, v2)
	sc := v2.Schema()
	item := sc.Lookup("Item")
	a := reasonr.NewArena()
	st, _, ok, err := s2.Load(ctx, "t1", a, item.Ref, a.ID(item.Ref, a.String("a")))
	f := a.Fields(st)
	if err != nil || !ok || a.Text(f[item.Field("sku").Ref]) != "A-1" || a.Text(f[item.Field("note").Ref]) != "—" {
		t.Fatalf("after the migration: %v", err)
	}
	rows, err := s2.Find(ctx, "t1", a, &reasonr.FindSpec{Type: item.Ref, Index: item.Index("byQty").Ref, Limit: 10, Cursor: reasonr.None})
	if err != nil || a.Len(rows.Records) != 2 || a.Text(a.Elems(a.Elems(rows.Records)[0])[item.Field("sku").Ref]) != "B-1" {
		t.Fatalf("a search by the new index: %v", err)
	}
	if errs := put(t, k2, sc, "c", "A-1", 1); len(errs) != 1 || errs[0] != "skuTaken" {
		t.Fatalf("uniqueness on the recomputed key: %v", errs)
	}
	if last, err := s2.LastSchema(ctx, "base"); err != nil || last.Lookup("Item").Field("note") == nil {
		t.Fatalf("the last schema: %v", err)
	}
}

// A personal field without an index, then an index on it: the blind field
// is built from the decrypted values (RFC §20).
const clientV1 = "role admin\n\nactor Item\n  id string\n  @sensitive code string?\n  qty int\n\n  command(admin) Put(@sensitive itemCode string, itemQty int)\n    put(itemCode: itemCode, itemQty: itemQty)\n\n  event put(@sensitive itemCode string?, itemQty int)\n    code = itemCode\n    qty = itemQty\n"

const clientV2 = "role admin\n\nactor Item\n  id string\n  @sensitive code string?\n  qty int\n\n  @unique(codeTaken)\n  index byCode(code)\n\n  command(admin) Put(@sensitive itemCode string, itemQty int)\n    put(itemCode: itemCode, itemQty: itemQty)\n\n  event put(@sensitive itemCode string?, itemQty int)\n    code = itemCode\n    qty = itemQty\n\n  error codeTaken\n"

func TestMigrationsBlind(t *testing.T) {
	ctx := context.Background()
	base := testStore(t, kindtest.NewPrograms())
	v1 := compile(t, clientV1)
	_, k1 := itemStore(t, base, v1)
	put(t, k1, v1.Schema(), "a", "A-1", 5)
	put(t, k1, v1.Schema(), "b", "B-1", 3)

	v2 := compile(t, clientV2)
	s2, k2 := itemStore(t, base, v2)
	item := v2.Schema().Lookup("Item")
	a := reasonr.NewArena()
	rows, err := s2.Find(ctx, "t1", a, &reasonr.FindSpec{Type: item.Ref, Index: item.Index("byCode").Ref, Limit: 10, Cursor: reasonr.None,
		Where: []reasonr.Cond{{Field: reasonr.FieldPath{item.Field("code").Ref}, Op: reasonr.OpEq, Value: a.String("B-1")}}})
	if err != nil || a.Len(rows.Records) != 1 || a.Text(a.Elems(a.Elems(rows.Records)[0])[item.Field("code").Ref]) != "B-1" {
		t.Fatalf("a search by the blind field after the migration: %v", err)
	}
	if errs := put(t, k2, v2.Schema(), "c", "A-1", 1); len(errs) != 1 || errs[0] != "codeTaken" {
		t.Fatalf("uniqueness on the blind field: %v", errs)
	}
	n, err := raw(base).Database().Collection("e_item").CountDocuments(ctx, bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "state", Value: bson.D{{Key: "$regex", Value: "A-1"}}}}, bson.D{{Key: "k_code", Value: "A-1"}}}}})
	if err != nil || n != 0 {
		t.Fatalf("plain text in the documents: %d %v", n, err)
	}
}

// Personal data migrations (RFC §20): a field became personal, was renamed
// with was, stopped being personal.
const codeModel = `role admin

actor Item
  id string
  FIELD
  qty int

  @unique(codeTaken)
  index byCode(NAME)

  command(admin) Put(PERSONAL itemCode string, itemQty int)
    put(itemCode: itemCode, itemQty: itemQty)
FORGET
  event put(PERSONAL itemCode string?, itemQty int)
    NAME = itemCode
    qty = itemQty

  event forgotten()

  error codeTaken
`

const forgetCmd = `
  command(admin) Forget()
    forget(id)
    forgotten()
`

func codeVersion(t *testing.T, field, name string, personal bool) *reasonr.Model {
	src := strings.ReplaceAll(codeModel, "FIELD", field)
	src = strings.ReplaceAll(src, "NAME", name)
	p, f := "", ""
	if personal {
		p, f = "@sensitive", forgetCmd
	}
	src = strings.ReplaceAll(strings.ReplaceAll(src, "PERSONAL", p), "FORGET", f)
	return compile(t, src)
}

func TestMigrationsPersonal(t *testing.T) {
	ctx := context.Background()
	base := testStore(t, kindtest.NewPrograms())
	count := func(filter bson.D) int64 {
		t.Helper()
		n, err := raw(base).Database().Collection("e_item").CountDocuments(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	load := func(s kindtest.RowStore, m *reasonr.Model, id, field string) string {
		t.Helper()
		item := m.Schema().Lookup("Item")
		a := reasonr.NewArena()
		rec, _, ok, err := s.Load(ctx, "t1", a, item.Ref, a.ID(item.Ref, a.String(id)))
		if err != nil || !ok {
			t.Fatalf("Load %s: %v %v", id, ok, err)
		}
		v := a.Elems(rec.Value())[item.Field(field).Ref]
		if v.Kind == reasonr.KindNone {
			return "none"
		}
		return a.Text(v)
	}
	find := func(s kindtest.RowStore, m *reasonr.Model, field, val string) int {
		t.Helper()
		item := m.Schema().Lookup("Item")
		a := reasonr.NewArena()
		rows, err := s.Find(ctx, "t1", a, &reasonr.FindSpec{Type: item.Ref, Index: item.Index("byCode").Ref, Limit: 10, Cursor: reasonr.None,
			Where: []reasonr.Cond{{Field: reasonr.FieldPath{item.Field(field).Ref}, Op: reasonr.OpEq, Value: a.String(val)}}})
		if err != nil {
			t.Fatal(err)
		}
		return a.Len(rows.Records)
	}
	sealed := bson.D{{Key: "sealed", Value: bson.D{{Key: "$exists", Value: true}}}}

	v1 := codeVersion(t, "code string?", "code", false)
	_, k1 := itemStore(t, base, v1)
	for _, id := range []string{"a", "b", "c"} {
		put(t, k1, v1.Schema(), id, strings.ToUpper(id)+"-1", 1)
	}

	// The field became personal: the values are encrypted, the key is blind.
	v2 := codeVersion(t, "@sensitive code string?", "code", true)
	s2, k2 := itemStore(t, base, v2)
	if n := count(bson.D{{Key: "state", Value: bson.D{{Key: "$regex", Value: "-1"}}}}); n != 0 || count(sealed) != 3 {
		t.Errorf("plain text after encryption: %d documents, %d with ciphertexts", n, count(sealed))
	}
	if load(s2, v2, "a", "code") != "A-1" || find(s2, v2, "code", "B-1") != 1 {
		t.Error("the value or the search after encryption")
	}
	if errs := put(t, k2, v2.Schema(), "d", "A-1", 1); len(errs) != 1 || errs[0] != "codeTaken" {
		t.Errorf("uniqueness after encryption: %v", errs)
	}
	item := v2.Schema().Lookup("Item")
	a := reasonr.NewArena()
	res, err := k2.Command(ctx, &kind.CommandRequest{Tenant: "t1", Call: reasonr.CommandCall{
		Entity: item.Ref, ID: a.ID(item.Ref, a.String("c")), Command: item.Method("Forget").Ref, Arena: a,
		Args: a.Record(0), Caller: reasonr.Caller{Kind: reasonr.CallerUser, Roles: []string{"admin"}}}})
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("Forget: %v", err)
	}
	res.Release()

	// The field is renamed: the ciphertext is re-encrypted under the new name.
	v3 := codeVersion(t, "@sensitive @was(code) sku string?", "sku", true)
	s3, _ := itemStore(t, base, v3)
	if load(s3, v3, "b", "sku") != "B-1" {
		t.Error("the value after the rename")
	}
	if n := count(bson.D{{Key: "sealed", Value: bson.D{{Key: "$regex", Value: `"code"`}}}}); n != 0 {
		t.Errorf("ciphertexts under the previous name: %d documents", n)
	}

	// The field stopped being personal: the values are decrypted, the
	// forgotten one is none, the key is plain.
	v4 := codeVersion(t, "@was(code) sku string?", "sku", false)
	s4, k4 := itemStore(t, base, v4)
	if n := count(sealed); n != 0 {
		t.Errorf("ciphertexts after decryption: %d documents", n)
	}
	if a, c, n := load(s4, v4, "a", "sku"), load(s4, v4, "c", "sku"), find(s4, v4, "sku", "B-1"); a != "A-1" || c != "none" || n != 1 {
		t.Errorf("after decryption: a = %s, c = %s, the search — %d documents", a, c, n)
	}
	if errs := put(t, k4, v4.Schema(), "e", "B-1", 1); len(errs) != 1 || errs[0] != "codeTaken" {
		t.Errorf("uniqueness after decryption: %v", errs)
	}
}
