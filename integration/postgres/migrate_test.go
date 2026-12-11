package postgres_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	reasonr "github.com/tycheg/reasonr-compiler"
	"github.com/tycheg/reasonr-engine/kind"
	"github.com/tycheg/reasonr-engine/kind/kindtest"
	"github.com/tycheg/reasonr-engine/port"
	postgres "github.com/tycheg/reasonr-postgres/src"
)

// Schema migrations (RFC §32): two model versions on one database.

const itemV1 = `role admin

aggregate Item
  id string
  code string
  qty int

  command(admin) Put(itemCode string, itemQty int)
    put(itemCode: itemCode, itemQty: itemQty)

  event put(itemCode string, itemQty int)
    code = itemCode
    qty = itemQty
`

// v2: the field code is renamed to sku (was), the field note and indexes
// on sku (unique) and qty are added.
const itemV2 = `role admin

aggregate Item
  id string
  @was(code) sku string
  qty int
  note string = "—"

  @unique(skuTaken)
  index bySku(sku)
  index byQty(qty)

  command(admin) Put(itemCode string, itemQty int)
    put(itemCode: itemCode, itemQty: itemQty)

  event put(itemCode string, itemQty int)
    sku = itemCode
    qty = itemQty

  error skuTaken(sku string)
`

func compile(t *testing.T, src string) *reasonr.Model {
	t.Helper()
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

// itemStore is a store in the pool pool with the model m for the tenant t1.
func itemStore(t *testing.T, pool *pgxpool.Pool, m *reasonr.Model) (kindtest.RowStore, kind.Kernel) {
	t.Helper()
	p := kindtest.NewPrograms()
	p.Set("t1", m)
	s := wrap(postgres.New(pool, postgres.Options{}), p)
	if err := s.EnsureSchema(context.Background(), "base", m.Schema(), []port.Tenant{"t1"}); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return s, newKernel(t, s, p)
}

func put(t *testing.T, k kind.Kernel, s *reasonr.Schema, id, code string, qty int64) []string {
	t.Helper()
	item := s.Lookup("Item")
	a := reasonr.NewArena()
	res, err := k.Command(context.Background(), &kind.CommandRequest{Tenant: "t1", Call: reasonr.CommandCall{
		Entity: item.Ref, ID: a.ID(item.Ref, a.String(id)), Command: item.Method("Put").Ref, Arena: a,
		Args: a.Record(0, a.String(code), reasonr.Int(qty)), Caller: reasonr.Caller{Kind: reasonr.CallerUser, Roles: []string{"admin"}},
	}})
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

func TestMigrations(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t, false)
	v1 := compile(t, itemV1)
	_, k1 := itemStore(t, pool, v1)
	put(t, k1, v1.Schema(), "a", "A-1", 5)
	put(t, k1, v1.Schema(), "b", "B-1", 3)

	// v2: the new key columns are filled from state (sku by the previous
	// name code), the indexes are created, the new field has its default.
	v2 := compile(t, itemV2)
	s2, k2 := itemStore(t, pool, v2)
	sc := v2.Schema()
	item := sc.Lookup("Item")
	a := reasonr.NewArena()
	st, v, ok, err := s2.Load(ctx, "t1", a, item.Ref, a.ID(item.Ref, a.String("a")))
	if err != nil || !ok || v != 1 {
		t.Fatalf("Load after the migration: %v %v", ok, err)
	}
	f := a.Fields(st)
	if a.Text(f[item.Field("sku").Ref]) != "A-1" || a.Text(f[item.Field("note").Ref]) != "—" {
		t.Fatalf("state after the migration: %s", a.Format(st.Value()))
	}
	rows, err := s2.Find(ctx, "t1", a, &reasonr.FindSpec{Type: item.Ref, Index: item.Index("byQty").Ref, Limit: 10, Cursor: reasonr.None})
	if err != nil || a.Len(rows.Records) != 2 || a.Text(a.Elems(a.Elems(rows.Records)[0])[item.Field("sku").Ref]) != "B-1" {
		t.Fatalf("a search by the new index: %v", err)
	}
	if errs := put(t, k2, sc, "c", "A-1", 1); len(errs) != 1 || errs[0] != "skuTaken" {
		t.Fatalf("uniqueness on the filled column: %v", errs)
	}
	var versions int
	if err := raw(s2).Pool().QueryRow(ctx, "select count(*) from rt_schema_versions where model = 'base'").Scan(&versions); err != nil || versions != 2 {
		t.Fatalf("schema versions %d: %v", versions, err)
	}
	last, err := s2.LastSchema(ctx, "base")
	if err != nil || last.Lookup("Item").Field("note") == nil {
		t.Fatalf("the last schema: %v", err)
	}
	// A repeated run changes nothing.
	if err := s2.EnsureSchema(ctx, "base", sc, []port.Tenant{"t1"}); err != nil {
		t.Fatal(err)
	}
}

// A personal field without an index, then an index on it: the blind column
// is built from the decrypted values (RFC §20).
const clientV1 = `role admin

actor Item
  id string
  @sensitive code string?
  qty int

  command(admin) Put(@sensitive itemCode string, itemQty int)
    put(itemCode: itemCode, itemQty: itemQty)

  event put(@sensitive itemCode string?, itemQty int)
    code = itemCode
    qty = itemQty
`

const clientV2 = `role admin

actor Item
  id string
  @sensitive code string?
  qty int

  @unique(codeTaken)
  index byCode(code)

  command(admin) Put(@sensitive itemCode string, itemQty int)
    put(itemCode: itemCode, itemQty: itemQty)

  event put(@sensitive itemCode string?, itemQty int)
    code = itemCode
    qty = itemQty

  error codeTaken
`

func TestMigrationsBlind(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t, false)
	v1 := compile(t, clientV1)
	_, k1 := itemStore(t, pool, v1)
	put(t, k1, v1.Schema(), "a", "A-1", 5)
	put(t, k1, v1.Schema(), "b", "B-1", 3)

	v2 := compile(t, clientV2)
	s2, k2 := itemStore(t, pool, v2)
	item := v2.Schema().Lookup("Item")
	a := reasonr.NewArena()
	rows, err := s2.Find(ctx, "t1", a, &reasonr.FindSpec{Type: item.Ref, Index: item.Index("byCode").Ref, Limit: 10, Cursor: reasonr.None,
		Where: []reasonr.Cond{{Field: reasonr.FieldPath{item.Field("code").Ref}, Op: reasonr.OpEq, Value: a.String("B-1")}}})
	if err != nil || a.Len(rows.Records) != 1 || a.Text(a.Elems(a.Elems(rows.Records)[0])[item.Field("code").Ref]) != "B-1" {
		t.Fatalf("a search by the blind column after the migration: %v", err)
	}
	if errs := put(t, k2, v2.Schema(), "c", "A-1", 1); len(errs) != 1 || errs[0] != "codeTaken" {
		t.Fatalf("uniqueness on the blind column: %v", errs)
	}
	var plain int
	if err := pool.QueryRow(ctx, "select count(*) from e_item where state::text like '%A-1%' or k_code = 'A-1'::bytea").Scan(&plain); err != nil || plain != 0 {
		t.Fatalf("plain text in the rows: %d %v", plain, err)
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
	pool := testPool(t, false)
	query := func(sql string) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, sql).Scan(&out); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return out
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

	v1 := codeVersion(t, "code string?", "code", false)
	_, k1 := itemStore(t, pool, v1)
	for _, id := range []string{"a", "b", "c"} {
		put(t, k1, v1.Schema(), id, strings.ToUpper(id)+"-1", 1)
	}

	// The field became personal: the values are encrypted, a blind column
	// replaces the plain one, search and uniqueness use it.
	v2 := codeVersion(t, "@sensitive code string?", "code", true)
	s2, k2 := itemStore(t, pool, v2)
	if got := query("select count(*)::text from e_item where state::text like '%-1%' or sealed is null"); got != "0" {
		t.Errorf("plain text after encryption: %s rows", got)
	}
	if got := query("select data_type from information_schema.columns where table_schema = current_schema() and table_name = 'e_item' and column_name = 'k_code'"); got != "bytea" {
		t.Errorf("key column: %s", got)
	}
	if load(s2, v2, "a", "code") != "A-1" || find(s2, v2, "code", "B-1") != 1 {
		t.Error("the value or the search after encryption")
	}
	if errs := put(t, k2, v2.Schema(), "d", "A-1", 1); len(errs) != 1 || errs[0] != "codeTaken" {
		t.Errorf("uniqueness after encryption: %v", errs)
	}
	if query("select bool_and(resealed)::text from rt_schema_versions") != "true" {
		t.Error("the schema version is not marked resealed")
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

	// The field is renamed: the ciphertext under the previous name is read
	// and re-encrypted under the new one.
	v3 := codeVersion(t, "@sensitive @was(code) sku string?", "sku", true)
	s3, _ := itemStore(t, pool, v3)
	if load(s3, v3, "b", "sku") != "B-1" {
		t.Error("the value after the rename")
	}
	if got := query(`select count(*)::text from e_item where sealed::text like '%"code"%'`); got != "0" {
		t.Errorf("ciphertexts under the previous name: %s rows", got)
	}

	// The field stopped being personal: the values are decrypted into
	// state, the forgotten one is none, a plain column replaces the blind one.
	// A new process is a new pool: the queries the previous one prepared
	// remember the previous key column type.
	fresh, err := pgxpool.NewWithConfig(ctx, pool.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	v4 := codeVersion(t, "@was(code) sku string?", "sku", false)
	s4, k4 := itemStore(t, fresh, v4)
	if got := query("select count(*)::text from e_item where sealed is not null or cardinality(subjects) > 0"); got != "0" {
		t.Errorf("ciphertexts after decryption: %s rows", got)
	}
	if a, c, n := load(s4, v4, "a", "sku"), load(s4, v4, "c", "sku"), find(s4, v4, "sku", "B-1"); a != "A-1" || c != "none" || n != 1 {
		t.Errorf("after decryption: a = %s, c = %s, the search — %d rows", a, c, n)
	}
	if got := query("select data_type from information_schema.columns where table_schema = current_schema() and table_name = 'e_item' and column_name = 'k_sku'"); got != "text" {
		t.Errorf("key column after decryption: %s", got)
	}
	if errs := put(t, k4, v4.Schema(), "e", "B-1", 1); len(errs) != 1 || errs[0] != "codeTaken" {
		t.Errorf("uniqueness after decryption: %v; indexes: %s; rows: %s", errs,
			query("select string_agg(indexdef, '; ') from pg_indexes where schemaname = current_schema() and tablename = 'e_item'"),
			query("select string_agg(id || '=' || coalesce(k_sku, 'null'), ', ') from e_item"))
	}
}
