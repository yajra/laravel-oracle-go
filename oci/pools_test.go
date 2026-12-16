package oci_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.yajrabox.com/oracle"
)

func TestLiveNamedPool(t *testing.T) {
	opts := liveOptions(t)
	raw := os.Getenv("ORACLE_TEST_ALT_URL")
	if raw == "" {
		t.Skip("set ORACLE_TEST_ALT_URL to use an additional schema")
	}
	alt, err := oracle.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	alt.Prefix = "audit_"
	alt.ServerVersion = "11g"
	alt.Session = map[string]string{"NLS_DATE_FORMAT": "YYYY-MM-DD"}
	raw, err = alt.URL()
	if err != nil {
		t.Fatal(err)
	}
	opts.Configure = func(cfg *config.Config, env *config.Env) {
		cfg.Database.Connections = map[string]config.Connection{"audit": {URL: raw, MaxConnections: 2}}
	}
	if _, err := laravel.Migrations(opts); err != nil {
		t.Fatal(err)
	}
	ctx := laraveltest.New(t, opts).Context()
	base := oracle.From(ctx)
	actx, audit, err := base.Connection(ctx, "audit")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := base.Connection(ctx, "unknown"); err == nil {
		t.Fatal("unknown connection")
	}
	if oracle.From(actx).Config().Prefix != "audit_" || oracle.From(ctx).Config().Prefix != "" {
		t.Error("named settings missing or leaked")
	}
	if owner, err := oracle.CurrentSchema(actx); err != nil || !strings.EqualFold(owner, alt.Username) {
		t.Fatalf("wrong schema: %v", err)
	}
	name := table(t, actx, audit.Schema(), func(b *oracle.Blueprint) { b.Integer("id") })
	q := audit.Table(name)
	stop := errors.New("stop")
	err = db.Transaction(actx, func(tx context.Context) error {
		named, service, err := oracle.From(tx).Connection(tx, "audit")
		if err != nil {
			return err
		}
		if !db.InTransaction(named) {
			return errors.New("lost transaction")
		}
		if err := service.Table(name).Insert(named, db.Values{"id": 1}); err != nil {
			return err
		}
		if count, err := q.Count(tx); err != nil || count != 1 {
			return fmt.Errorf("transactional read %d: %v", count, err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if n, err := q.Count(actx); err != nil || n != 0 {
		t.Fatalf("rollback %d: %v", n, err)
	}
	var tasks sync.WaitGroup
	for i := range 12 {
		tasks.Go(func() {
			target, want := ctx, "YYYY-MM-DD HH24:MI:SS"
			if i%2 == 0 {
				target, want = actx, "YYYY-MM-DD"
			}
			got, err := db.SelectOne[string](target, "select value from nls_session_parameters where parameter='NLS_DATE_FORMAT'")
			if err != nil || got != want {
				t.Errorf("session date %q want %q: %v", got, want, err)
			}
		})
	}
	tasks.Wait()
}

func TestLiveReadReplica(t *testing.T) {
	opts := liveOptions(t)
	readerURL := os.Getenv("ORACLE_TEST_ALT_URL")
	if readerURL == "" {
		t.Skip("set ORACLE_TEST_ALT_URL for the reader")
	}
	reader, err := oracle.ParseURL(readerURL)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := oracle.ParseURL(os.Getenv("ORACLE_TEST_URL"))
	if err != nil {
		t.Fatal(err)
	}
	opts.Configure = func(cfg *config.Config, env *config.Env) {
		cfg.Database.WriteURL = cfg.Database.URL
		cfg.Database.URL = readerURL
		cfg.Database.ReadHosts = []string{readerURL}
	}
	ctx := laraveltest.New(t, opts).Context()
	if !strings.EqualFold(oracle.From(ctx).Config().Username, writer.Username) {
		t.Error("schema tools need the writer's configuration")
	}
	q := oracle.From(ctx).Table("dual").SelectRaw("user")
	check := func(ctx context.Context, want string) error {
		got, err := q.First[string](ctx)
		if err != nil || !strings.EqualFold(got, want) {
			return fmt.Errorf("unexpected account in read: %v", err)
		}
		return nil
	}
	if err := check(ctx, reader.Username); err != nil {
		t.Fatal(err)
	}
	if err := check(db.Writer(ctx), writer.Username); err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(ctx, func(tx context.Context) error { return check(tx, writer.Username) }); err != nil {
		t.Fatal(err)
	}
	name := table(t, ctx, oracle.From(ctx).Schema(), func(b *oracle.Blueprint) { b.Integer("id") })
	if ok, err := oracle.From(ctx).Schema().HasTable(ctx, name); err != nil || !ok {
		t.Fatalf("writer metadata: %v", err)
	}
}
