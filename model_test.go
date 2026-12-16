package oracle_test

import (
	"reflect"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/validation"
	"go.yajrabox.com/oracle"
)

type blogPost struct {
	ID      int64
	Title   string
	Skipped string `db:"-"`
}

type customPost struct {
	ID   int64  `db:"post_key"`
	Body string `db:"content,clob"`
}

func (customPost) TableName() string { return "articles" }

func TestModelMapping(t *testing.T) {
	opts := laravel.Options{Packages: []laravel.Package{oracle.New()}, Env: config.NewEnv(map[string]string{"APP_ENV": "testing", "DB_PREFIX": "web_"})}
	ctx := laraveltest.New(t, opts).Context()
	for _, tc := range []struct {
		query oracle.Query
		want  string
	}{
		{oracle.Model[blogPost]{}.Query(ctx), `select "ID", "TITLE" from "WEB_BLOG_POSTS"`},
		{oracle.Model[customPost]{}.Query(ctx), `select "POST_KEY", "CONTENT" from "WEB_ARTICLES"`},
		{oracle.Model[customPost]{Table: "posts"}.Query(ctx), `select "POST_KEY", "CONTENT" from "WEB_POSTS"`},
	} {
		if sql, _, err := tc.query.ToSQL(); err != nil || sql != tc.want {
			t.Fatalf("%s, want %s: %v", sql, tc.want, err)
		}
	}
	if _, _, err := (oracle.Model[struct{ Value string }]{}).Query(ctx).ToSQL(); err == nil {
		t.Fatal("accepted missing ID")
	}
}

func TestOptionalValues(t *testing.T) {
	q := oracle.DefaultConfig().Table("posts")
	var absent *validation.Sometimes[int]
	row := db.Values{
		"omitted": validation.Sometimes[string]{},
		"none":    absent,
		"title":   validation.Sometimes[string]{Value: "ok", Present: true},
		"hits":    validation.Sometimes[int]{Present: true},
		"body":    validation.Sometimes[*string]{Present: true},
	}
	expected := db.Values{"title": "ok", "hits": 0, "body": (*string)(nil)}
	for _, compile := range []func(db.Values) (string, []any, error){
		func(row db.Values) (string, []any, error) { return q.InsertSQL(row) },
		func(row db.Values) (string, []any, error) { return q.InsertOrIgnoreSQL(row) },
		func(row db.Values) (string, []any, error) {
			return q.UpsertSQL([]db.Values{row}, []string{"title"}, nil)
		},
		q.WhereEq("id", 2).UpdateSQL,
	} {
		sql, args, err := compile(row)
		want, binds, werr := compile(expected)
		if err != nil || werr != nil || sql != want || !reflect.DeepEqual(args, binds) {
			t.Fatalf("%s %+v (%v), want %s %+v (%v)", sql, args, err, want, binds, werr)
		}
	}
	if len(row) != 5 {
		t.Fatal("mutated input")
	}
	if n, err := q.Update(t.Context(), db.Values{"title": validation.Sometimes[string]{}}); err != nil || n != 0 {
		t.Fatalf("omitted patch: %d/%v", n, err)
	}
}
