package oracle_test

import (
	"strings"
	"testing"

	"go.yajrabox.com/oracle"
)

func TestSchemaVersionGates(t *testing.T) {
	legacy := oracle.DefaultConfig()
	for _, define := range []func(*oracle.Blueprint){
		func(b *oracle.Blueprint) { b.String("name", 30).Invisible() },
		func(b *oracle.Blueprint) { b.ID(); b.Vector("vec", 10) },
		func(b *oracle.Blueprint) { b.String("name", 1).Collation("BINARY_CI") },
		func(b *oracle.Blueprint) { b.Integer("key").GeneratedAs() },
		func(b *oracle.Blueprint) { b.String("title", 0) },
		func(b *oracle.Blueprint) { b.ID(); b.ID("key") },
		func(b *oracle.Blueprint) { b.Integer("id"); b.Integer("ID") },
		func(b *oracle.Blueprint) { b.Integer("id"); b.ForeignKey("", []string{"id"}, "other", nil) },
	} {
		if sql, err := legacy.Schema().CreateSQL("jobs", define); err == nil {
			t.Errorf("accepted %v", sql)
		}
	}
	ddl, err := legacy.Schema().CreateSQL("jobs", func(b *oracle.Blueprint) { b.ID(); b.String("name", 32) })
	if err != nil || len(ddl) != 3 || !strings.Contains(ddl[1], "create sequence \"JOBS_ID_SEQ\"") || !strings.Contains(ddl[2], ":new.\"ID\"") {
		t.Fatalf("%v: %v", ddl, err)
	}
}

func TestSchemaQualifiersAndDefaults(t *testing.T) {
	c := oracle.DefaultConfig()
	c.ServerVersion = "23ai"
	c.Prefix = "x_"
	c.SchemaPrefix = "own"
	ddl, err := c.Schema().CreateSQL("sales.jobs", func(b *oracle.Blueprint) {
		b.ID().Always().StartingValue(10)
		b.String("name", 60).Default("O'Brien").Comment("user's name")
		b.Enum("state", "draft", "closed").Nullable()
		b.TimestampTZ("created_at", 6).UseCurrent()
		b.Unique("jobs_name", "name")
		b.Vector("embedding", 3).Invisible()
		b.VectorIndex("jobs_vec", "embedding")
		b.Index("name_idx", "name").Online()
	})
	if err != nil {
		t.Fatal(err)
	}
	sql := strings.Join(ddl, "\n")
	for _, want := range []string{"\"SALES\".\"X_JOBS\"", "generated always as identity (start with 10)", "default 'O''Brien'", "is 'user''s name'", "check (\"STATE\" in ('draft', 'closed'))", "timestamp(6) with time zone default CURRENT_TIMESTAMP", "vector(3) invisible", "organization neighbor partitions distance cosine", `create index "NAME_IDX" on "SALES"."X_JOBS" ( "NAME" ) online`} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %s in %s", want, sql)
		}
	}
}
