package oci_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.yajrabox.com/oracle"
)

// TestLivePHPModels uses Laravel OCI8's own test model and PDO driver on
// the other side of each read. No PHP runtime is needed by the Go package.
func TestLivePHPModels(t *testing.T) {
	root := os.Getenv("LARAVEL_OCI8_DIR")
	if root == "" {
		t.Skip("set LARAVEL_OCI8_DIR to a Laravel OCI8 checkout with development dependencies")
	}
	ctx := live(t)
	c := oracle.From(ctx).Config()
	if c.Prefix != "" || c.CurrentSchema != "" || c.SchemaPrefix != "" || c.ExternalAuth {
		t.Fatal("use an unprefixed test login with password authentication for both clients")
	}
	name := uniqueName()
	s := c.Schema()
	if exists, err := s.HasTable(ctx, name); err != nil || exists {
		t.Fatalf("expected an unused table name: %v, %v", exists, err)
	}
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := s.DropIfExists(clean, name); err != nil {
			t.Error(err)
		}
		if exists, err := s.HasSequence(clean, name+"_id_seq"); err != nil || exists {
			t.Errorf("leftover PHP sequence: %v, %v", exists, err)
		}
	})
	test, err := filepath.Abs("../testdata/OracleModelTest.php")
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]any{
		"table": name,
		"connection": map[string]any{
			"host": c.Host, "port": c.Port, "database": c.Database, "service_name": c.ServiceName,
			"tns": c.TNS, "username": c.Username, "password": c.Password, "server_version": c.ServerVersion,
			"charset": c.Charset, "protocol": c.Protocol,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	php := func(phase string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "php", "vendor/bin/phpunit", "--do-not-cache-result", "--fail-on-skipped", "--colors=never", test)
		cmd.Dir = root
		cmd.Env = []string{"ORACLE_MODEL_PHASE=" + phase}
		for _, key := range []string{"PATH", "HOME", "TMPDIR", "PHPRC", "PHP_INI_SCAN_DIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH", "OCI_LIB_DIR", "ORACLE_HOME", "TNS_ADMIN", "LANG"} {
			if v, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+v)
			}
		}
		cmd.Stdin = bytes.NewReader(input)
		// PHPUnit can include raw connection details in failure reports.
		// Emit just the phase and process status in shared logs.
		if err := cmd.Run(); err != nil {
			t.Fatalf("Laravel OCI8 %s failed in %s: %v", phase, root, err)
		}
	}
	verify := func(payload []byte, want ...string) {
		t.Helper()
		var got []string
		if err := json.Unmarshal(payload, &got); err != nil || !slices.Equal(got, want) {
			t.Fatalf("JSON BLOB: %q, want %q, %v", got, want, err)
		}
	}
	type file struct {
		ID                   int64
		First                []byte `db:"blob_1,blob"`
		Second               []byte `db:"blob_2,blob"`
		Status               int
		CreatedAt, UpdatedAt time.Time
	}
	php("seed")
	files := oracle.Model[file]{Table: name}
	old, err := files.Find(ctx, 1)
	if err != nil || old.ID != 1 || old.Status != 1 || old.CreatedAt.IsZero() {
		t.Fatalf("PHP record: %v", err)
	}
	verify(old.First, "PHP", "Café ✓")
	verify(old.Second, "α", "β")
	if err := files.Update(ctx, &old, db.Values{"blob_1": []byte(`["updated in Go","漢字"]`), "status": 2}); err != nil {
		t.Fatal(err)
	}
	fresh := file{First: []byte(`["created in Go"]`), Second: []byte(`["😊"]`), Status: 3}
	if err := files.Create(ctx, &fresh); err != nil || fresh.ID != 2 || fresh.UpdatedAt.IsZero() {
		t.Fatalf("Go record: id=%d, %v", fresh.ID, err)
	}
	php("respond")
	fresh, err = files.Find(ctx, 2)
	if err != nil || fresh.Status != 4 {
		t.Fatalf("PHP response: status=%d, %v", fresh.Status, err)
	}
	verify(fresh.First, "created in Go")
	verify(fresh.Second, "confirmed in PHP")
}
