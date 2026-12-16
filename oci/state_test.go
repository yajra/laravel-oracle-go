package oci_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.yajrabox.com/oracle"
	"go.yajrabox.com/oracle/oci"
)

func TestLiveTableDump(t *testing.T) {
	if os.Getenv("ORACLE_TEST_TOOLS") != "1" {
		t.Skip("set ORACLE_TEST_TOOLS=1 with exp and imp available")
	}
	ctx := live(t)
	c := oracle.From(ctx).Config()
	c.Prefix = "go_"
	s := c.Schema()
	name := table(t, ctx, s, func(b *oracle.Blueprint) { b.Integer("id"); b.String("label", 80) })
	if err := c.Table(name).Insert(ctx, db.Values{"id": 1, "label": "discard me"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "table dump.dmp")
	if err := c.DumpTables(ctx, path, name); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("dump file %v, %v", info, err)
	}
	if err := c.DumpTables(ctx, path, name); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite: %v", err)
	}
	if err := s.Drop(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadSchema(ctx, path); err != nil {
		t.Fatal(err)
	}
	cols, err := s.Columns(ctx, name)
	if err != nil || len(cols) != 2 || cols[1].Name != "label" {
		t.Fatalf("import: %+v, %v", cols, err)
	}
	if n, err := c.Table(name).Count(ctx); err != nil || n != 0 {
		t.Fatalf("rows imported: %d, %v", n, err)
	}
	missing := filepath.Join(t.TempDir(), "missing.dmp")
	err = c.DumpTables(ctx, missing, uniqueName())
	if err == nil || !strings.Contains(err.Error(), "EXP-00011") || strings.Contains(err.Error(), c.Password) {
		t.Fatalf("missing table: %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial file retained")
	}
}

// Only use an additional, empty schema for these destructive tests.
func resetSchema(t *testing.T) (context.Context, oracle.Config) {
	t.Helper()
	raw := os.Getenv("ORACLE_TEST_RESET_URL")
	if raw == "" {
		t.Skip("set ORACLE_TEST_RESET_URL to a dedicated empty schema")
	}
	c, err := oracle.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	c.LibDir = os.Getenv("OCI_LIB_DIR")
	c.ServerVersion = os.Getenv("DB_SERVER_VERSION")
	conn, err := oracle.Open(c, oci.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := conn.Context(context.Background())
	if n, err := db.SelectOne[int](ctx, "select count(*) from user_objects"); err != nil || n != 0 {
		t.Fatalf("reset tests require a separate, empty application schema: %d objects, %v", n, err)
	}
	return ctx, c
}

func TestLiveReset(t *testing.T) {
	ctx, c := resetSchema(t)
	s := c.Schema()
	parent, child, view, typ, seq := uniqueName(), uniqueName(), uniqueName(), uniqueName(), uniqueName()
	if err := s.Create(ctx, parent, func(b *oracle.Blueprint) { b.ID(); b.Geography("location").Nullable() }); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, child, func(b *oracle.Blueprint) { b.ID(); b.BigInteger("parent_id"); b.Foreign("", "parent_id", parent, "id") }); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSequence(ctx, seq, oracle.SequenceOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"create view " + view + " as select location from " + parent,
		"create type " + typ + " as object (label varchar2(15))",
		`create table "CaseSensitive" (id number)`,
		`create table "CASESENSITIVE" (id number)`,
	} {
		if _, err := db.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(ctx, `insert into mdsys.user_sdo_geom_metadata (table_name,column_name,diminfo,srid)
		select ?,column_name,diminfo,srid from mdsys.user_sdo_geom_metadata where table_name=?`, view, parent); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(ctx, "delete from mdsys.user_sdo_geom_metadata where table_name=?", view); err != nil {
			t.Error(err)
		}
	}()
	wrong := c
	wrong.SchemaPrefix = "another_schema"
	if err := wrong.Schema().DropAllTables(ctx); err == nil {
		t.Fatal("expected foreign owner rejection")
	}
	wrong = c
	wrong.Prefix = "app_"
	if err := wrong.Schema().DropAllTables(ctx); err == nil {
		t.Fatal("expected prefix rejection")
	}
	if err := db.Transaction(ctx, func(tx context.Context) error { return s.DropAllTables(tx) }); err == nil {
		t.Fatal("implicit commit")
	}
	if err := s.DropAllTables(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Tables(ctx); err != nil || len(got) != 0 {
		t.Fatalf("leftover tables: %v %v", got, err)
	}
	if ok, err := s.HasSequence(ctx, seq); err != nil || ok {
		t.Fatalf("leftover sequence: %t %v", ok, err)
	}
	if ok, err := s.HasView(ctx, view); err != nil || !ok {
		t.Fatalf("view: %t %v", ok, err)
	}
	names, err := db.Select[string](ctx, "select table_name from mdsys.user_sdo_geom_metadata where table_name in (?,?)", parent, view)
	if err != nil || len(names) != 1 || names[0] != view {
		t.Fatalf("view metadata: %v, %v", names, err)
	}
	if err := s.DropAllViews(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.DropAllTypes(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SelectOne[int](ctx, "select count(*) from user_objects"); err != nil || n != 0 {
		t.Fatalf("leftover objects: %d, %v", n, err)
	}
}

func TestLiveOwnerDump(t *testing.T) {
	if os.Getenv("ORACLE_TEST_OWNER_DUMP") != "1" {
		t.Skip("set ORACLE_TEST_OWNER_DUMP=1 with full database export support")
	}
	ctx, c := resetSchema(t)
	s := c.Schema()
	name := uniqueName()
	if err := s.Create(ctx, name, func(b *oracle.Blueprint) { b.String("title", 80) }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.DropAllTables(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := c.Table(name).Insert(ctx, db.Values{"title": "omit"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "schema.dmp")
	if err := c.DumpSchema(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := s.DropAllTables(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadSchema(ctx, path); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Table(name).Count(ctx); err != nil || n != 0 {
		t.Fatalf("imported table: %d, %v", n, err)
	}
}

func TestLiveConstraintRestore(t *testing.T) {
	ctx, c := resetSchema(t)
	s := c.Schema()
	t.Cleanup(func() {
		if err := s.DropAllTables(ctx); err != nil {
			t.Error(err)
		}
	})
	for _, stmt := range []string{
		"create table parents (id number primary key)",
		`create table "Children" (id number, constraint "ParentLink" foreign key (id) references parents)`,
		`create table app_children (id number, constraint "AppLink" foreign key (id) references parents enable novalidate)`,
		`create table other_children (id number, constraint "OtherLink" foreign key (id) references parents disable)`,
	} {
		if _, err := db.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	check := func(ctx context.Context, name, expected string) {
		t.Helper()
		got, err := db.SelectOne[string](ctx, `select status||' '||validated from user_constraints where constraint_name=?`, name)
		if err != nil || got != expected {
			t.Fatalf("%s: %s, expected %s, %v", name, got, expected, err)
		}
	}
	restored := func() {
		check(ctx, "ParentLink", "ENABLED VALIDATED")
		check(ctx, "AppLink", "ENABLED NOT VALIDATED")
		check(ctx, "OtherLink", "DISABLED NOT VALIDATED")
	}
	restored()
	stop := errors.New("failed maintenance")
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	err := s.WithoutForeignKeys(child, func(maintenance context.Context) error {
		check(maintenance, "ParentLink", "DISABLED NOT VALIDATED")
		check(maintenance, "AppLink", "DISABLED NOT VALIDATED")
		cancel()
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("canceled maintenance: %v", err)
	}
	restored()
	filtered := c
	filtered.Prefix = "app_"
	if err := filtered.Schema().WithoutForeignKeys(ctx, func(maintenance context.Context) error {
		check(maintenance, "ParentLink", "ENABLED VALIDATED")
		check(maintenance, "AppLink", "DISABLED NOT VALIDATED")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	restored()
	wrong := c
	wrong.SchemaPrefix = "another_schema"
	if err := wrong.Schema().WithoutForeignKeys(ctx, func(context.Context) error {
		t.Fatal("wrong owner")
		return nil
	}); err == nil {
		t.Fatal("expected foreign owner rejection")
	}
}
