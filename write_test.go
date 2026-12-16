package oracle_test

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.yajrabox.com/oracle"
)

func TestWriteGuards(t *testing.T) {
	q := oracle.DefaultConfig().Table("jobs")
	if _, _, err := q.InsertSQL(db.Values{"id": 1}, db.Values{"key": 1}); err == nil {
		t.Fatal("different keys accepted")
	}
	if _, _, err := q.UpsertSQL([]db.Values{{"id": 1}}, nil, nil); err == nil {
		t.Fatal("missing match accepted")
	}
	if _, _, err := q.UpdateSQL(db.Values{"options->path": "x"}); err == nil {
		t.Fatal("11g JSON update accepted")
	}
	c := oracle.DefaultConfig()
	c.ServerVersion = "19c"
	if _, _, err := c.Table("jobs").UpdateSQL(db.Values{"options->x": "x", "options->y": "y"}); err == nil {
		t.Fatal("two updates to the same JSON column")
	}
	if _, _, err := q.Where("id", "bad", 1).UpdateSQL(db.Values{"id": 1}); err == nil {
		t.Fatal("bad predicate discarded")
	}
	if _, err := oracle.ProcedureSQL("bad();end;"); err == nil {
		t.Fatal("invalid routine accepted")
	}
	if _, err := oracle.ProcedureSQL("pkg.call", sql.Named("p", 1), sql.Named("P", 2)); err == nil {
		t.Fatal("duplicate name accepted")
	}
}

func TestUpdateBindingOrder(t *testing.T) {
	c := oracle.DefaultConfig()
	c.ServerVersion = "21c"
	q := c.Table("users u").Join("jobs j", "u.id", "=", "j.user_id").WhereEq("j.state", "open")
	sql, args, err := q.UpdateSQL(db.Values{"u.hits": db.Raw("hits + ?", 2), "options->flags": []string{"x", "y"}})
	if err != nil || !strings.Contains(sql, "where \"ROWID\" in (select \"U\".\"ROWID\"") || !reflect.DeepEqual(args, []any{"[\"x\",\"y\"]", 2, "open"}) {
		t.Fatalf("%s %#v: %v", sql, args, err)
	}
	sql, args, err = c.Table("cache").InsertOrIgnoreSQL(db.Values{"key": "k", "value": "v"})
	if err != nil || strings.Contains(sql, "\"LARAVEL_SOURCE\".\"VALUE\" =") || !reflect.DeepEqual(args, []any{"k", "v"}) {
		t.Fatalf("%s %#v: %v", sql, args, err)
	}
}
