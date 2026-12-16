package oci_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.yajrabox.com/oracle"
)

func cleanupMigrationTables(t *testing.T, ctx context.Context, tables ...string) {
	t.Helper()
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		for _, name := range tables {
			if err := oracle.From(c).Schema().DropIfExists(c, name); err != nil {
				t.Error(err)
			}
		}
	})
}

func TestLiveMigrations(t *testing.T) {
	opts := liveOptions(t)
	ledger, people := uniqueName(), uniqueName()
	stop := errors.New("expected migration failure")
	fail := true
	insert := func(name string) func(context.Context) error {
		return func(ctx context.Context) error {
			if !db.InTransaction(ctx) {
				return errors.New("missing data transaction")
			}
			if err := oracle.From(ctx).Table(people).Insert(ctx, db.Values{"name": name}); err != nil {
				return err
			}
			if name == "Ada" && fail {
				return stop
			}
			return nil
		}
	}
	opts.Register = func(app *laravel.Registrar) error {
		app.Migrations(db.Migration{Name: "002_grace", Run: insert("Grace")})
		return nil
	}
	opts.Migrations = []db.Migration{
		{Name: "003_ada", Run: insert("Ada")},
		{Name: "001_create", NoTransaction: true, Run: func(ctx context.Context) error {
			if db.InTransaction(ctx) {
				return errors.New("DDL joined the tracking transaction")
			}
			return oracle.From(ctx).Schema().Create(ctx, people, func(b *oracle.Blueprint) {
				b.String("name", 40)
			})
		}},
	}
	steps, err := laravel.Migrations(opts)
	if err != nil {
		t.Fatal(err)
	}
	var started []string
	m := oracle.Migrator{Migrations: steps, Table: ledger, Starting: func(name string) { started = append(started, name) }}
	opts.Commands = []laravel.Command{m}
	client := laraveltest.New(t, opts)
	ctx := client.Context()
	cleanupMigrationTables(t, ctx, people, ledger)
	if n, err := m.Migrate(ctx); n != 2 || !errors.Is(err, stop) {
		t.Fatalf("partial run: %d, %v", n, err)
	}
	if got, err := oracle.From(ctx).Table(people).Get[string](ctx); err != nil || !reflect.DeepEqual(got, []string{"Grace"}) {
		t.Fatalf("failed migration should roll back: %v, %v", got, err)
	}
	fail = false
	client.Command("oracle:migrate").AssertSuccessful().AssertErrorOutputContains("003_ada").AssertErrorOutputContains("Applied 1")
	client.Command("oracle:migrate").AssertSuccessful().AssertErrorOutputContains("Applied 0")
	if !reflect.DeepEqual(started, []string{"001_create", "002_grace", "003_ada", "003_ada"}) || steps[0].Name != "002_grace" {
		t.Fatalf("execution order or mutated plan: %v, %s", started, steps[0].Name)
	}
	type record struct {
		Migration string
		Batch     int
	}
	want := []record{{"001_create", 1}, {"002_grace", 1}, {"003_ada", 2}}
	got, err := oracle.From(ctx).Table(ledger).Select("migration", "batch").OrderBy("id").Get[record](ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ledger: %+v, %v", got, err)
	}
}

func TestLiveMigrationLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(live(t), 20*time.Second)
	defer cancel()
	m := oracle.Migrator{Table: uniqueName()}
	cleanupMigrationTables(t, ctx, m.Table)
	if err := db.Transaction(ctx, func(tx context.Context) error {
		_, err := m.Migrate(tx)
		return err
	}); err == nil || !strings.Contains(err.Error(), "inside a transaction") {
		t.Fatalf("nested migration: %v", err)
	}
	count := 0
	m.Migrations = []db.Migration{{Name: "001_lock", NoTransaction: true, Run: func(ctx context.Context) error {
		count++
		if count != 1 {
			return errors.New("second runner executed a locked step")
		}
		// A second runner uses a distinct connection while the first holds
		// its lock. NOWAIT must return ORA-00054 before entering Run again.
		if n, err := m.Migrate(ctx); n != 0 || oracle.ErrorCode(err) != 54 {
			return errors.New("competing runner did not report a busy migration table")
		}
		return nil
	}}}
	if n, err := m.Migrate(ctx); n != 1 || err != nil {
		t.Fatalf("first runner: %d, %v", n, err)
	}
	if n, err := m.Migrate(ctx); n != 0 || err != nil || count != 1 {
		t.Fatalf("repeat: %d, %v, calls=%d", n, err, count)
	}
	db.From(ctx).Pool().SetMaxOpenConns(1)
	m.Migrations[0].Name = "002_pending"
	if n, err := m.Migrate(ctx); n != 0 || err == nil || !strings.Contains(err.Error(), "two writer connections") {
		t.Fatalf("no spare writer: %d, %v", n, err)
	}
}
