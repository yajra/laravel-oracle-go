package oracle_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yajrabox.com/oracle"
)

func TestSchemaToolGuards(t *testing.T) {
	c := oracle.DefaultConfig()
	c.Host, c.Username, c.ServiceName = "db", "app", "pdb"
	c.Password = "test-only"
	path := filepath.Join(t.TempDir(), "my schema.dmp")
	ctx := t.Context()
	for _, mutate := range []func(*oracle.Config){
		func(c *oracle.Config) { c.Username = "app@other" },
		func(c *oracle.Config) { c.ExternalAuth = true },
		func(c *oracle.Config) { c.CurrentSchema = "OTHER" },
		func(c *oracle.Config) { c.SchemaPrefix = "OTHER" },
		func(c *oracle.Config) { c.Password += "\nextra" },
		func(c *oracle.Config) { c.TNS = "OTHER" },
		func(c *oracle.Config) { c.ServiceName = "" },
	} {
		other := c
		mutate(&other)
		if err := other.DumpSchema(ctx, path); err == nil || strings.Contains(err.Error(), c.Password) {
			t.Fatalf("settings: %v", err)
		}
	}
	if err := c.DumpTables(ctx, path); err == nil {
		t.Fatal("expected missing table error")
	}
	if err := c.DumpTables(ctx, path, "app.other"); err == nil {
		t.Fatal("accepted other schema")
	}
	if err := c.DumpSchema(ctx, path+",second.dmp"); err == nil {
		t.Fatal("accepted multiple files")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.DumpSchema(cancelled, path); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a file before validating options")
	}
	if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.DumpSchema(ctx, path); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite attempt: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "existing" {
		t.Fatalf("existing file changed: %v", err)
	}
}
