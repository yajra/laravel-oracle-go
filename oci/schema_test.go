package oci_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.yajrabox.com/oracle"
	"go.yajrabox.com/oracle/oci"
)

func uniqueName() string { return "OG_" + strings.ToUpper(rand.Text()[:10]) }
func table(t *testing.T, ctx context.Context, s oracle.Schema, define func(*oracle.Blueprint)) string {
	t.Helper()
	name := uniqueName()
	err := s.Create(ctx, name, define)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := s.DropIfExists(c, name); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func TestLiveSchema(t *testing.T) {
	ctx := live(t)
	service := oracle.From(ctx)
	s := service.Schema()
	parent := table(t, ctx, s, func(b *oracle.Blueprint) { b.ID().StartingValue(20).IncrementBy(2) })
	idx := uniqueName()
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.ID()
		b.String("name", 40).Comment("editor's name")
		b.BigInteger("parent_id")
		b.Decimal("amount", 10, 2).Nullable()
		b.Timestamps()
		b.Foreign("", "parent_id", parent, "id").CascadeOnDelete()
		b.Index(idx, "name", "parent_id")
	})
	if ok, err := s.HasTable(ctx, name); err != nil || !ok {
		t.Fatalf("table %t: %v", ok, err)
	}
	cols, err := s.Columns(ctx, name)
	if err != nil || len(cols) != 6 || cols[0].Name != "id" || cols[0].Type != "bigint" || cols[1].Length != 40 || cols[1].Comment != "editor's name" || !cols[3].Nullable || cols[3].Type != "decimal" {
		t.Fatalf("columns %+v: %v", cols, err)
	}
	expressionIndex := uniqueName()
	if _, err := db.Exec(ctx, "create index "+expressionIndex+" on "+name+" (upper(name), parent_id desc)"); err != nil {
		t.Fatal(err)
	}
	indexes, err := s.Indexes(ctx, name)
	if err != nil || !slices.ContainsFunc(indexes, func(i oracle.IndexInfo) bool {
		return i.Primary && i.Unique && reflect.DeepEqual(i.Columns, []string{"id"})
	}) || !slices.ContainsFunc(indexes, func(i oracle.IndexInfo) bool {
		return i.Name == strings.ToLower(idx) && reflect.DeepEqual(i.Columns, []string{"name", "parent_id"})
	}) {
		t.Fatalf("indexes %+v: %v", indexes, err)
	}
	if !slices.ContainsFunc(indexes, func(i oracle.IndexInfo) bool {
		return i.Name == strings.ToLower(expressionIndex) && len(i.Columns) == 2 && strings.Contains(i.Columns[0], "UPPER") && reflect.DeepEqual(i.Directions, []string{"asc", "desc"})
	}) {
		t.Fatalf("expression index: %+v", indexes)
	}
	fks, err := s.ForeignKeys(ctx, name)
	if err != nil || len(fks) != 1 || fks[0].OnDelete != "cascade" || fks[0].ForeignTable != strings.ToLower(parent) || !reflect.DeepEqual(fks[0].Columns, []string{"parent_id"}) {
		t.Fatalf("foreign keys %+v: %v", fks, err)
	}
	id, err := service.Table(parent).InsertGetID(ctx, nil)
	if err != nil || id != 20 {
		t.Fatalf("start %d: %v", id, err)
	}
	if err := service.Table(name).Insert(ctx, db.Values{"name": "a", "parent_id": id}); err != nil {
		t.Fatal(err)
	}
	if err := service.Table(name).Insert(ctx, db.Values{"name": "b", "parent_id": 999}); db.FailureOf(err) != db.ForeignKeyViolation {
		t.Fatalf("invalid parent: %v", err)
	}
	if err := s.Alter(ctx, name, func(b *oracle.Blueprint) { b.String("note", 20).Nullable() }); err != nil {
		t.Fatal(err)
	}
	if err := s.Change(ctx, name, func(b *oracle.Blueprint) { b.String("note", 40).Nullable() }); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameColumn(ctx, name, "note", "memo"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasColumn(ctx, name, "memo"); err != nil || !ok {
		t.Fatalf("renamed column %t: %v", ok, err)
	}
	if err := s.DropColumns(ctx, name, "memo"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasColumn(ctx, name, "memo"); err != nil || ok {
		t.Fatalf("dropped column %t: %v", ok, err)
	}
	if _, err := service.Table(parent).WhereEq("id", id).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := service.Table(name).Count(ctx); err != nil || n != 0 {
		t.Fatalf("cascade %d: %v", n, err)
	}
}

func TestLiveLegacySequence(t *testing.T) {
	ctx := live(t)
	c := oracle.From(ctx).Config()
	c.ServerVersion = "11g"
	s := c.Schema()
	name := table(t, ctx, s, func(b *oracle.Blueprint) { b.ID().StartingValue(7); b.String("name", 40) })
	if ok, err := s.HasSequence(ctx, name+"_id_seq"); err != nil || !ok {
		t.Fatalf("sequence %t: %v", ok, err)
	}
	id, err := c.Table(name).InsertGetID(ctx, db.Values{"name": "test"})
	if err != nil || id != 7 {
		t.Fatalf("legacy id %d: %v", id, err)
	}
	if err := s.Drop(ctx, name); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasSequence(ctx, name+"_id_seq"); err != nil || ok {
		t.Fatalf("leftover sequence %t: %v", ok, err)
	}
	seq := uniqueName()
	if err := s.CreateSequence(ctx, seq, oracle.SequenceOptions{Start: 11, Increment: 3, NoCache: true}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.DropSequence(ctx, seq); err != nil {
			t.Error(err)
		}
	}()
	err = db.Transaction(ctx, func(tx context.Context) error {
		for _, want := range []int64{11, 14} {
			n, err := s.NextValue(tx, seq)
			if err != nil || n != want {
				return fmt.Errorf("next %d: %v", n, err)
			}
			n, err = s.CurrentValue(tx, seq)
			if err != nil || n != want {
				return fmt.Errorf("current %d: %v", n, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLiveJSON(t *testing.T) {
	ctx := live(t)
	for _, version := range []string{"19c", "21c"} {
		t.Run(version, func(t *testing.T) {
			c := oracle.From(ctx).Config()
			c.ServerVersion = version
			name := table(t, ctx, c.Schema(), func(b *oracle.Blueprint) { b.ID(); b.JSON("options") })
			q := c.Table(name)
			if err := q.Insert(ctx, db.Values{"options": "invalid"}); err == nil {
				t.Fatal("invalid JSON accepted")
			}
			id, err := q.InsertGetID(ctx, db.Values{"options": `{"tags":["alpha","beta"],"theme":"light"}`})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := q.WhereEq("id", id).Update(ctx, db.Values{"options->theme": "dark"}); err != nil {
				t.Fatal(err)
			}
			if _, err := q.WhereEq("id", id).Update(ctx, db.Values{"options->enabled": true}); err != nil {
				t.Fatal(err)
			}
			got, err := q.WhereJSONContainsKey("options->theme").WhereJSONLength("options->tags", "=", 2).WhereJSONContains("options->tags", []string{"alpha", "beta"}).WhereEq("options->enabled", true).Select("options->theme as theme").First[string](ctx)
			for term, want := range map[string]bool{"beta": false, "gamma": true} {
				if ok, err := q.WhereJSONDoesntContain("options->tags", term).Exists(ctx); err != nil || ok != want {
					t.Fatalf("negative JSON match %q: %t, %v", term, ok, err)
				}
			}
			if err != nil || got != "dark" {
				t.Fatalf("JSON %q: %v", got, err)
			}
		})
	}
}

func TestLiveSpatial(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx).Schema()
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.ID()
		b.Geography("location").Nullable()
		b.Geometry("point", 0).Nullable()
	})
	var srid int
	if err := db.From(ctx).QueryRowContext(ctx, "select srid from mdsys.user_sdo_geom_metadata where table_name=? and column_name='LOCATION'", name).Scan(&srid); err != nil || srid != 4326 {
		t.Fatalf("SRID %d: %v", srid, err)
	}
	idx := uniqueName()
	if err := s.Alter(ctx, name, func(b *oracle.Blueprint) { b.SpatialIndex(idx, "location") }); err != nil {
		t.Fatal(err)
	}
	if err := s.DropIndex(ctx, idx); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		got, err := db.SelectOne[int](ctx, "select count(*) from mdsys.user_sdo_geom_metadata where table_name=?", name)
		if err != nil || got != want {
			t.Fatalf("metadata %d want %d: %v", got, want, err)
		}
	}
	check(2)
	if err := s.DropColumns(ctx, name, "point", "missing"); err == nil {
		t.Fatal("invalid drop accepted")
	}
	check(2)
	if err := s.DropColumns(ctx, name, "point"); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := s.DropIfExists(ctx, name); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestLiveSpatialMissingTable(t *testing.T) {
	ctx := live(t)
	name := uniqueName()
	_, err := db.Exec(ctx, `insert into mdsys.user_sdo_geom_metadata (table_name,column_name,diminfo,srid)
		values (?,'SHAPE',mdsys.sdo_dim_array(mdsys.sdo_dim_element('X',-1,1,0.005),mdsys.sdo_dim_element('Y',-1,1,0.005)),null)`, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(ctx, "delete from mdsys.user_sdo_geom_metadata where table_name=?", name); err != nil {
			t.Error(err)
		}
	}()
	s := oracle.From(ctx).Schema()
	for _, withView := range []bool{false, true} {
		if withView {
			if _, err := db.Exec(ctx, "create view "+name+" as select dummy from dual"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := db.Exec(ctx, "drop view "+name); err != nil {
					t.Error(err)
				}
			}()
		}
		if err := s.DropIfExists(ctx, name); err != nil {
			t.Fatal(err)
		}
		n, err := db.SelectOne[int](ctx, "select count(*) from mdsys.user_sdo_geom_metadata where table_name=?", name)
		if err != nil || n != 1 {
			t.Fatalf("orphan metadata %d: %v", n, err)
		}
	}
}

func TestLiveVector(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx).Schema()
	if _, err := s.CreateSQL("test", func(b *oracle.Blueprint) { b.Vector("embedding", 3) }); err != nil {
		t.Skip("set DB_SERVER_VERSION=23ai or later to test vectors")
	}
	name := table(t, ctx, s, func(b *oracle.Blueprint) { b.ID(); b.Vector("embedding", 3) })
	idx := uniqueName()
	if err := s.Alter(ctx, name, func(b *oracle.Blueprint) { b.VectorIndex(idx, "embedding") }); err != nil {
		t.Fatal(err)
	}
	q := oracle.From(ctx).Table(name)
	for _, v := range []string{"[1,0,0]", "[0,1,0]"} {
		if err := q.Insert(ctx, db.Values{"embedding": db.Raw("to_vector(?)", v)}); err != nil {
			t.Fatal(err)
		}
	}
	type hit struct {
		ID       int
		Distance float64
	}
	v := []float64{1, 0, 0}
	rows, err := q.Select("id").SelectVectorDistance("embedding", v, "distance").WhereVectorSimilarTo("embedding", v, 0.9).Get[hit](ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != 1 || rows[0].Distance != 0 {
		t.Fatalf("vector %+v: %v", rows, err)
	}
	if err := s.DropIndex(ctx, idx); err != nil {
		t.Fatal(err)
	}
}

func TestLiveDictionary(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx).Schema()
	tbl := object(t, ctx, "table", "(id number)")
	view := object(t, ctx, "view", "as select id from "+tbl)
	if ok, err := s.HasView(ctx, view); err != nil || !ok {
		t.Fatalf("view %t: %v", ok, err)
	}
	views, err := s.Views(ctx)
	if err != nil || !slices.ContainsFunc(views, func(v db.ViewInfo) bool { return v.Name == strings.ToLower(view) && v.Definition != "" }) {
		t.Fatalf("view listing: %v", err)
	}
	tables, err := s.Tables(ctx)
	if err != nil || !slices.ContainsFunc(tables, func(n db.TableInfo) bool { return n.Name == strings.ToLower(tbl) }) {
		t.Fatalf("table listing: %v", err)
	}
	if _, err := s.Types(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Schemas(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := oracle.ThreadCount(ctx); err != nil {
		t.Fatal(err)
	}
	if banner, err := oracle.ServerVersion(ctx); err != nil || !strings.Contains(banner, "Oracle") {
		t.Fatalf("version %q: %v", banner, err)
	}
	if _, err := oracle.CurrentSchema(ctx); err != nil {
		t.Fatal(err)
	}
	err = db.From(ctx).QueryRowContext(ctx, "select dummy from dual where 1=0").Scan(new(string))
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no rows: %v", err)
	}
}

func TestLiveText(t *testing.T) {
	ctx := live(t)
	if n, err := db.SelectOne[int](ctx, "select count(*) from session_roles where role='CTXAPP'"); err != nil || n == 0 {
		t.Skip("multi-column Oracle Text requires CTXAPP")
	}
	s := oracle.From(ctx).Schema()
	base := uniqueName() + "_FULLTEXT_IDX"
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.ID()
		b.String("title", 80)
		b.Text("body")
		b.FullText(base, "title", "body")
	})
	q := oracle.From(ctx).Table(name)
	if err := q.Insert(ctx, db.Values{"title": "Sunny", "body": "Sunflower garden"}); err != nil {
		t.Fatal(err)
	}
	if n, err := q.WhereFullText("body", "sunflower").Count(ctx); err != nil || n != 1 {
		t.Fatalf("text count %d: %v", n, err)
	}
	if err := s.Drop(ctx, name); err != nil {
		t.Fatal(err)
	}
	n, err := db.SelectOne[int](ctx, "select count(*) from ctxsys.ctx_user_preferences where substr(pre_name,1,10) = ?", base[:10])
	if err != nil || n != 0 {
		t.Fatalf("text preferences %d: %v", n, err)
	}
}

func TestLiveGeneratedColumns(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx).Schema()
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.ID()
		b.String("name", 40)
		b.String("capital", 40).VirtualAs("upper(name)").Nullable()
		b.String("note", 40).Invisible().Nullable()
		b.Enum("state", "draft", "closed").Default("draft")
		b.Timestamp("created_at", 6).UseCurrent()
	})
	q := oracle.From(ctx).Table(name)
	if err := q.Insert(ctx, db.Values{"name": "One"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Insert(ctx, db.Values{"name": "bad", "state": "bogus"}); db.FailureOf(err) != db.CheckViolation {
		t.Fatalf("enum: %v", err)
	}
	cols, err := s.Columns(ctx, name)
	if err != nil || !slices.ContainsFunc(cols, func(c oracle.ColumnInfo) bool { return c.Name == "capital" && c.Generation != nil && c.Default == nil }) || !slices.ContainsFunc(cols, func(c oracle.ColumnInfo) bool { return c.Name == "note" && c.Invisible }) {
		t.Fatalf("columns %+v: %v", cols, err)
	}
	before, err := q.Rows(ctx)
	if err != nil || len(before) != 1 || before[0]["capital"] != "ONE" {
		t.Fatalf("before %+v: %v", before, err)
	}
	if _, ok := before[0]["note"]; ok {
		t.Fatal("invisible column returned")
	}
	if err := s.SetVisible(ctx, name, "note", true); err != nil {
		t.Fatal(err)
	}
	after, err := q.Rows(ctx)
	if err != nil || len(after) != 1 {
		t.Fatal(err)
	}
	if _, ok := after[0]["note"]; !ok {
		t.Fatal("SELECT * used stale metadata")
	}
}

func TestLiveCrossSchemaSpatial(t *testing.T) {
	raw := os.Getenv("ORACLE_TEST_ALT_URL")
	if raw == "" {
		t.Skip("set ORACLE_TEST_ALT_URL to an isolated second schema")
	}
	ctx := live(t)
	primary, err := oracle.CurrentSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, err := oracle.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	c.LibDir = os.Getenv("OCI_LIB_DIR")
	other, err := oracle.Open(c, oci.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	alt := other.Context(ctx)
	owner, err := oracle.CurrentSchema(alt)
	if err != nil || owner == primary {
		t.Fatalf("second schema must be distinct: %v", err)
	}
	name := table(t, ctx, oracle.From(ctx).Schema(), func(b *oracle.Blueprint) {
		b.ID()
		b.Geography("location").Nullable()
	})
	if _, err := other.Exec(alt, "create table "+name+" (id number)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := other.Exec(alt, "drop table "+name+" purge"); err != nil {
			t.Error(err)
		}
	}()
	if _, err := other.Exec(alt, "grant alter on "+name+" to "+oracle.Quote(primary)); err != nil {
		t.Fatal(err)
	}
	q := oracle.From(ctx).Config()
	q.CurrentSchema = owner
	switched, err := oracle.Open(q, oci.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer switched.Close()
	changed := switched.Context(ctx)
	if got, err := oracle.CurrentSchema(changed); err != nil || got != owner {
		t.Fatalf("switched schema %q: %v", got, err)
	}
	if err := q.Schema().Alter(changed, name, func(b *oracle.Blueprint) { b.Geometry("location", 0).Nullable() }); err != nil {
		t.Fatal(err)
	}
	if err := q.Schema().Alter(changed, name, func(b *oracle.Blueprint) { b.SpatialIndex(uniqueName(), "location") }); oracle.ErrorCode(err) != 20001 {
		t.Fatalf("foreign index: %v", err)
	}
	if exists, err := c.Schema().HasColumn(alt, name, "location"); err != nil || !exists {
		t.Fatalf("missing column on the second schema: %v", err)
	}
	// A table-level ALTER grant permits ADD but Oracle can require a
	// system privilege to drop columns. Both paths must preserve our SRID.
	if err := q.Schema().DropColumns(ctx, owner+"."+name, "location"); err != nil && oracle.ErrorCode(err) != 1031 {
		t.Fatal(err)
	}
	n, err := db.SelectOne[int](ctx, "select count(*) from mdsys.user_sdo_geom_metadata where table_name=? and srid=4326", name)
	if err != nil || n != 1 {
		t.Fatalf("owner metadata %d: %v", n, err)
	}
}

func TestLiveManualTrigger(t *testing.T) {
	ctx := live(t)
	c := oracle.From(ctx).Config()
	c.Prefix = "tr_"
	c.SchemaPrefix = c.Username
	s := c.Schema()
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.BigInteger("code")
		b.Primary("", "code")
		b.String("name", 20)
	})
	seq, trigger := uniqueName(), uniqueName()
	if err := s.CreateSequence(ctx, seq, oracle.SequenceOptions{Start: 13, Increment: 3}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.DropSequence(ctx, seq); err != nil {
			t.Error(err)
		}
	}()
	if err := s.CreateAutoIncrementTrigger(ctx, name, "code", trigger, seq); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasTrigger(ctx, trigger); err != nil || !ok {
		t.Fatalf("created: %v, %v", ok, err)
	}
	for _, row := range []struct {
		values db.Values
		want   int64
	}{
		{db.Values{"name": "fresh"}, 13},
		{db.Values{"name": "manual", "code": 27}, 27},
		{db.Values{"name": "next"}, 16},
	} {
		if id, err := c.Table(name).InsertGetID(ctx, row.values, "code"); err != nil || id != row.want {
			t.Fatalf("key %d, want %d: %v", id, row.want, err)
		}
	}
	for range 2 {
		if err := s.DropTrigger(ctx, trigger); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.HasTrigger(ctx, trigger); err != nil || ok {
		t.Fatalf("dropped: %v, %v", ok, err)
	}
	if ok, err := s.HasSequence(ctx, seq); err != nil || !ok {
		t.Fatalf("sequence: %v, %v", ok, err)
	}
}

func TestLiveTruncateCascade(t *testing.T) {
	ctx := live(t)
	c := oracle.From(ctx).Config()
	s := c.Schema()
	parent := table(t, ctx, s, func(b *oracle.Blueprint) { b.ID() })
	child := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.BigInteger("parent_id")
		b.Foreign("", "parent_id", parent, "id").CascadeOnDelete()
	})
	id, err := c.Table(parent).InsertGetID(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Table(child).Insert(ctx, db.Values{"parent_id": id}); err != nil {
		t.Fatal(err)
	}
	if err := c.Table(parent).Truncate(ctx, false); oracle.ErrorCode(err) != 2266 {
		t.Fatalf("missing FK restriction: %v", err)
	}
	if err := c.Table(parent).Truncate(ctx, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{child, parent} {
		if n, err := c.Table(name).Count(ctx); n != 0 || err != nil {
			t.Fatalf("%s: %d, %v", name, n, err)
		}
	}
}

func TestLiveSchemaChanges(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx).Schema()
	source := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.Comment("first table's comment")
		b.Integer("id")
		b.Primary("", "id")
	})
	err := s.Alter(ctx, source, func(b *oracle.Blueprint) {
		b.String("added", 32).Nullable()
		b.Integer("id")
		b.String("skipped", 32).Nullable()
	})
	if oracle.ErrorCode(err) != 1430 || !strings.Contains(err.Error(), "statement 2 of 3") {
		t.Fatalf("duplicate column: %v", err)
	}
	for col, want := range map[string]bool{"added": true, "skipped": false} {
		if ok, err := s.HasColumn(ctx, source, col); err != nil || ok != want {
			t.Fatalf("%s after partial DDL: %v %v", col, ok, err)
		}
	}
	destination, idx, renamed, key := uniqueName(), uniqueName(), uniqueName(), uniqueName()
	if err := s.Rename(ctx, source, destination); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.DropIfExists(ctx, destination); err != nil {
			t.Error(err)
		}
	}()
	if err := s.Alter(ctx, destination, func(b *oracle.Blueprint) {
		b.Date("event_date").UseCurrent()
		b.Real("score").Nullable()
		b.Index(idx, "event_date")
		b.Unique(key, "added")
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameIndex(ctx, idx, renamed); err != nil {
		t.Fatal(err)
	}
	if err := s.DropIndex(ctx, renamed); err != nil {
		t.Fatal(err)
	}
	if err := s.DropConstraint(ctx, destination, key); err != nil {
		t.Fatal(err)
	}
	if err := s.DropPrimary(ctx, destination); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.Indexes(ctx, destination); err != nil || len(keys) > 0 {
		t.Fatalf("leftover indexes: %v, %v", keys, err)
	}
}

func TestLiveDeferredForeignKey(t *testing.T) {
	ctx := live(t)
	c := oracle.From(ctx)
	s := c.Schema()
	parent := table(t, ctx, s, func(b *oracle.Blueprint) { b.Integer("id"); b.Primary("", "id") })
	child := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.Integer("parent_id").Nullable()
		b.Foreign("", "parent_id", parent, "id").NullOnDelete().Deferrable(true).NotValid()
	})
	if err := db.Transaction(ctx, func(tx context.Context) error {
		if err := c.Table(child).Insert(tx, db.Values{"parent_id": 22}); err != nil {
			return err
		}
		return c.Table(parent).Insert(tx, db.Values{"id": 22})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Table(parent).WhereEq("id", 22).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Table(child).WhereNull("parent_id").Count(ctx); err != nil || n != 1 {
		t.Fatalf("null on delete: %d, %v", n, err)
	}
}

func TestLiveExplicitTextDrop(t *testing.T) {
	ctx := live(t)
	if n, err := db.SelectOne[int](ctx, "select count(*) from session_roles where role='CTXAPP'"); err != nil || n == 0 {
		t.Skip("multi-column Oracle Text requires CTXAPP")
	}
	s := oracle.From(ctx).Schema()
	index := uniqueName()
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.String("subject", 50)
		b.Text("body")
		b.FullText(index, "subject", "body")
	})
	if err := s.DropFullText(ctx, index, 2); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SelectOne[int](ctx, "select count(*) from ctxsys.ctx_user_preferences where pre_name=?", index+"_PREFERENCE"); err != nil || n != 0 {
		t.Fatalf("leftover preference: %d %v", n, err)
	}
	if keys, err := s.Indexes(ctx, name); err != nil || len(keys) != 0 {
		t.Fatalf("indexes after drop: %v %v", keys, err)
	}
	if err := s.Alter(ctx, name, func(b *oracle.Blueprint) { b.FullText(index, "body") }); err != nil {
		t.Fatal(err)
	}
	if err := s.DropFullText(ctx, index, 1); err != nil {
		t.Fatal(err)
	}
}
