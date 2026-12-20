package oracle_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.yajrabox.com/oracle"
)

func TestConfiguration(t *testing.T) {
	for _, host := range []string{"db", "db,db2", "::1", ""} {
		c := oracle.DefaultConfig()
		c.Host, c.ServiceName, c.Username, c.Password = host, "free", "user", "p@ss/?#"
		if host == "" {
			c.TNS = "sales"
		}
		c.SessionVars = map[string]string{"nls_date_format": "YYYY"}
		c.Session = map[string]string{"NLS_DATE_FORMAT": "HH24:MI:SS", "CURRENT_SCHEMA": "sales"}
		raw, err := c.URL()
		if err != nil {
			t.Fatal(err)
		}
		got, err := oracle.ParseURL(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got.Username != c.Username || got.Password != c.Password || got.Host != host || got.TNS != c.TNS {
			t.Fatalf("connection fields changed for %q", host)
		}
		sql, err := got.SessionSQL()
		if err != nil || !strings.Contains(sql, "NLS_DATE_FORMAT  = 'HH24:MI:SS'") || !strings.Contains(sql, "CURRENT_SCHEMA  = sales") {
			t.Fatalf("%s: %v", sql, err)
		}
		if strings.Contains(fmt.Sprintf("%+v %#v", got, got), c.Password) {
			t.Fatal("password exposed")
		}
	}
}
func TestPackageRegistration(t *testing.T) {
	p := oracle.New(func(c *oracle.Config) { c.SessionVars = map[string]string{"NLS_DATE_FORMAT": "YYYY"} })
	for _, prefix := range []string{"one_", "two_"} {
		opts := laravel.Options{Packages: []laravel.Package{p}, Env: config.NewEnv(map[string]string{"APP_ENV": "testing", "DB_PREFIX": prefix})}
		if _, err := laravel.Migrations(opts); err != nil {
			t.Fatal(err)
		}
		ctx := laraveltest.New(t, opts).Context()
		s := oracle.From(ctx)
		c := s.Config()
		c.SessionVars["NLS_DATE_FORMAT"] = "bad"
		if s.Config().Prefix != prefix || s.Config().SessionVars["NLS_DATE_FORMAT"] != "YYYY" {
			t.Fatal("shared configuration")
		}
	}
}
func TestInvalidSettings(t *testing.T) {
	for key, value := range map[string]string{"DB_SERVER_VERSION": "bad", "ORA_MAX_NAME_LEN": "-1", "DB_PORT": "bad", "DB_SCHEMA": "bad value"} {
		opts := laravel.Options{Env: config.NewEnv(map[string]string{"APP_ENV": "testing", key: value}), Packages: []laravel.Package{oracle.New()}}
		if app, err := laravel.New(opts); err == nil {
			app.Close()
			t.Errorf("accepted %s", key)
		}
	}
	_, err := oracle.ParseURL("oracle://sample:secret@host:bad/xe")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("invalid URL handling")
	}
}
func TestRebind(t *testing.T) {
	input := "select ?, '?', \"?\", 'it''s ?', q'[isn't ?]', Q'!?!', /* ? */ ? from dual -- ?\nwhere ? = :value"
	want := "select :1, '?', \"?\", 'it''s ?', q'[isn't ?]', Q'!?!', /* ? */ :2 from dual -- ?\nwhere :3 = :value"
	if got := oracle.Rebind(input); got != want {
		t.Fatal(got)
	}
}
func TestBranchAndOrder(t *testing.T) {
	c := oracle.DefaultConfig()
	c.Prefix = "p_"
	c.SchemaPrefix = "sales"
	base := c.Table("users as u").WhereEq("u.id", 1)
	var group sync.WaitGroup
	for i := range 24 {
		group.Go(func() {
			sql, args, err := base.WhereEq("name", i).ToSQL()
			if err != nil || sql != "select * from \"SALES\".\"P_USERS\" \"P_U\" where \"P_U\".\"ID\" = ? and \"NAME\" = ?" || !reflect.DeepEqual(args, []any{1, i}) {
				t.Errorf("%s %v: %v", sql, args, err)
			}
		})
	}
	group.Wait()
	q := base.Join("posts as p", "p.owner", "=", "a.id").Join("authors a", "a.user_id", "=", "u.id")
	sql, _, err := q.ToSQL()
	if err != nil || strings.Index(sql, "P_AUTHORS") > strings.Index(sql, "P_POSTS") {
		t.Fatalf("%s: %v", sql, err)
	}
}
func TestUnsupportedPredicates(t *testing.T) {
	users := oracle.DefaultConfig().Table("users")
	for _, q := range []oracle.Query{users.Where("id", "bad op", 1), users.WhereIn("id", 1), users.WhereIn("id", [][]int{{1}}), users.WhereDatePart("bad", "id", "=", 1), users.Select("json->name"), users.WhereJSONContainsKey("data->key"), users.WhereVectorSimilarTo("v", []float64{1}, 0.8), users.Limit(-1), users.ForPage(0, 10)} {
		if sql, _, err := q.ToSQL(); err == nil {
			t.Errorf("accepted %s", sql)
		}
	}
}

func TestSensitiveConfiguration(t *testing.T) {
	opts := laravel.Options{
		Packages: []laravel.Package{oracle.New()}, Env: config.NewEnv(map[string]string{
			"APP_ENV": "testing", "DB_PASSWORD": "fake-secret-a", "DB_TNS": "fake-secret-b",
		}),
	}
	s := oracle.From(laraveltest.New(t, opts).Context())
	for _, v := range []any{s, s.Config(), s.Table("jobs").WhereEq("name", "fake-secret-c"), s.Schema()} {
		if strings.Contains(fmt.Sprintf("%v %+v %#v", v, v, v), "fake-secret") {
			t.Errorf("credentials leaked when printing %T", v)
		}
		if data, err := json.Marshal(v); err != nil || strings.Contains(string(data), "fake-secret") {
			t.Errorf("unexpected JSON encoding for %T: %v", v, err)
		}
	}
}

func TestInvalidPartition(t *testing.T) {
	for _, column := range []string{"", "  "} {
		if _, _, err := oracle.DefaultConfig().Table("jobs").GroupLimit(2, column).ToSQL(); err == nil {
			t.Errorf("missing group column %q must not become a global limit", column)
		}
	}
}

func TestBlobStreamingConfig(t *testing.T) {
	c := oracle.FromEnv(config.NewEnv(map[string]string{"DB_BLOB_AS_STREAM": "true", "DB_TNS": "test"}))
	if !c.BlobAsStream || oracle.DefaultConfig().BlobAsStream {
		t.Fatal("stream option must be opt-in")
	}
	raw, err := c.URL()
	if err != nil {
		t.Fatal(err)
	}
	got, err := oracle.ParseURL(raw)
	if err != nil || !got.BlobAsStream {
		t.Fatalf("stream setting lost: %v", err)
	}
}
