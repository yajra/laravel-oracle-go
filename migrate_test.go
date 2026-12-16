package oracle_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.yajrabox.com/oracle"
)

func TestMigrationValidationBeforeIO(t *testing.T) {
	valid := db.Migration{Name: "valid", Run: func(context.Context) error { return nil }}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, bad := range []oracle.Migrator{
		{Table: "migrations m"},
		{Migrations: []db.Migration{valid, valid}},
		{Migrations: []db.Migration{valid, {Name: "nil"}}},
		{Migrations: []db.Migration{{Run: valid.Run, Name: "  "}}},
		{Migrations: []db.Migration{{Run: valid.Run, Name: strings.Repeat("a", 256)}}},
	} {
		if n, err := bad.Migrate(ctx); n != 0 || err == nil || errors.Is(err, context.Canceled) {
			t.Fatalf("validation: %d, %v", n, err)
		}
	}
	if _, err := (oracle.Migrator{}).Migrate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}
