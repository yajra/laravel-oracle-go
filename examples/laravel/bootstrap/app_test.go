package bootstrap_test

import (
	"os"
	"testing"

	"example.com/oracle-demo/bootstrap"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.yajrabox.com/oracle"
)

func TestConfigurePHPConnection(t *testing.T) {
	options := bootstrap.Options()
	options.Env = config.NewEnv(map[string]string{
		"APP_ENV": "testing", "DB_CONNECTION": "oracle", "DB_HOST": "db", "DB_SERVICE_NAME": "sales", "DB_USERNAME": "app", "DB_SERVER_VERSION": "19c",
	})
	if _, err := laravel.Migrations(options); err != nil {
		t.Fatal(err)
	}
	client := laraveltest.New(t, options)
	ctx := client.Context()
	if db.From(ctx).Dialect() != oracle.Dialect || oracle.From(ctx).Config().ServiceName != "sales" {
		t.Fatal("not the default connection")
	}
}

func TestMissingSettings(t *testing.T) {
	opts := bootstrap.Options()
	opts.Env = config.NewEnv(map[string]string{"APP_ENV": "testing", "DB_CONNECTION": "oracle"})
	if app, err := laravel.New(opts); err == nil {
		app.Close()
		t.Fatal("expected a startup error")
	}
}

func TestLiveRequest(t *testing.T) {
	raw := os.Getenv("ORACLE_TEST_URL")
	if raw == "" {
		t.Skip("set ORACLE_TEST_URL for the live request")
	}
	opts := bootstrap.Options()
	opts.Env = config.NewEnv(map[string]string{
		"APP_ENV": "testing", "DATABASE_URL": raw, "OCI_LIB_DIR": os.Getenv("OCI_LIB_DIR"),
		"CACHE_STORE": "memory", "SESSION_DRIVER": "memory", "QUEUE_CONNECTION": "sync",
	})
	client := laraveltest.New(t, opts)
	client.GetJSON("/api/oracle").AssertOK().AssertExactJSON([]map[string]string{{"dummy": "X"}})
}
