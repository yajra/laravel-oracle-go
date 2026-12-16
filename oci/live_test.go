package oci_test

import (
	"context"
	"os"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.yajrabox.com/oracle"
	"go.yajrabox.com/oracle/oci"
)

func liveOptions(t *testing.T) laravel.Options {
	t.Helper()
	url := os.Getenv("ORACLE_TEST_URL")
	if url == "" {
		t.Skip("set ORACLE_TEST_URL to an isolated test schema")
	}
	return laravel.Options{
		Drivers:  []db.Driver{oci.Driver},
		Packages: []laravel.Package{oracle.New()},
		Env: config.NewEnv(map[string]string{
			"APP_ENV": "testing", "DATABASE_URL": url, "DB_SERVER_VERSION": os.Getenv("DB_SERVER_VERSION"), "OCI_LIB_DIR": os.Getenv("OCI_LIB_DIR"),
			"QUEUE_CONNECTION": "sync", "CACHE_STORE": "memory", "SESSION_DRIVER": "memory", "LOG_CHANNEL": "stderr",
		}),
	}
}
func live(t *testing.T) context.Context {
	t.Helper()
	return laraveltest.New(t, liveOptions(t)).Context()
}

func TestLiveDual(t *testing.T) {
	type result struct {
		Dummy string `json:"dummy"`
	}
	opts := liveOptions(t)
	opts.Routes = laravel.Routes{API: func(router *routing.Router, _ *config.Config) {
		router.Get("/oracle", func(r *web.Request) *web.Response {
			q := oracle.From(r).Table("dual")
			if r.URL.Query().Has("empty") {
				q = q.WhereIn("dummy", []string{})
			}
			rows, err := q.Get[result](r)
			if err != nil {
				t.Error(err)
				return web.Text("query failed").WithStatus(500)
			}
			return web.JSON(rows)
		})
	}}
	client := laraveltest.New(t, opts)
	client.GetJSON("/api/oracle").AssertOK().AssertExactJSON([]result{{"X"}})
	client.GetJSON("/api/oracle?empty=1").AssertOK().AssertExactJSON([]result{})
	ctx := client.Context()
	dummy, err := oracle.From(ctx).Table("dual").WhereNotIn("dummy", []string{}).First[string](ctx)
	if err != nil || dummy != "X" {
		t.Fatalf("dummy %q: %v", dummy, err)
	}
	v, err := db.SelectOne[int](ctx, "select ? + ? from dual", 19, 23)
	if err != nil || v != 42 {
		t.Fatalf("sum %d: %v", v, err)
	}
	v, err = db.Table("DUAL").WhereEq("DUMMY", "X").Count(ctx)
	if err != nil || v != 1 {
		t.Fatalf("db.Table count %d: %v", v, err)
	}
}
