package oracle_test

import (
	"database/sql"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"go.yajrabox.com/oracle"
)

func TestPHPParity(t *testing.T) {
	buf, err := os.ReadFile("testdata/php.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string]map[string]json.RawMessage
	if err = json.Unmarshal(buf, &fixtures); err != nil {
		t.Fatal(err)
	}
	for version, cases := range fixtures {
		t.Run(version, func(t *testing.T) {
			c := oracle.DefaultConfig()
			c.ServerVersion = version
			c.Host, c.Database, c.ConnectTimeout, c.ExpireTime = "db", "xe", 8, 5
			check := func(name string, sql any, args []any, err error) {
				t.Helper()
				t.Run(name, func(t *testing.T) {
					if err != nil {
						t.Fatal(err)
					}
					if args == nil {
						args = []any{}
					}
					var want, got any
					if err := json.Unmarshal(cases[name], &want); err != nil {
						t.Fatal(err)
					}
					data, err := json.Marshal([]any{sql, args})
					if err != nil {
						t.Fatal(err)
					}
					if err = json.Unmarshal(data, &got); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("got %s\nwant %s", data, cases[name])
					}
				})
				delete(cases, name)
			}
			dsn, err := c.DSN()
			check("sid", dsn, nil, err)
			key, err := (oracle.Model[struct{ ID int64 }]{Table: "users@remote"}).QualifiedKeyName()
			check("linkedKey", key, nil, err)
			cluster := c
			cluster.Host, cluster.ServiceName, cluster.LoadBalance = "db, db2", "service", "no"
			dsn, err = cluster.DSN()
			check("cluster", dsn, nil, err)
			users := c.Table("users")
			orders := c.Table("orders").Select("user_id").WhereEq("status", "open")
			score := c.Table("scores").Select("score").WhereColumn("user_id", "=", "users.id").WhereEq("status", "published")
			prefixed := c
			prefixed.Prefix = "p_"
			queries := map[string]oracle.Query{
				"rightJoin":       users.Select("orders.id").RightJoin("orders", "orders.user_id", "=", "users.id"),
				"rightJoinSub":    users.Select("o.user_id").RightJoinSub(orders, "o", "o.user_id", "=", "users.id"),
				"crossJoin":       users.Select("users.id", "orders.id as order_id").CrossJoin("orders"),
				"moreFilters":     users.WhereNotNull("name").OrWhereIn("id", []int{7, 8}).OrWhereNotIn("id", []int{9, 10}).OrWhereRaw("score > ?", 20),
				"orGroup":         users.WhereEq("id", 3).OrWhereGroup(func(q oracle.Query) oracle.Query { return q.WhereEq("status", "active").WhereNotNull("name") }),
				"sharedLock":      users.WhereEq("id", 4).SharedLock(),
				"plainUnion":      users.Select("id").Union(c.Table("staff").Select("id")),
				"groupLimit":      users.Select("id", "name").OrderBy("id").GroupLimit(2, "team_id").Offset(1),
				"subselect":       users.Select("id").SelectSub(score, "score").WhereEq("active", 1),
				"betweenSub":      users.WhereBetween(score, 10, 20).OrderBy("id"),
				"whereExists":     users.WhereExists(orders),
				"whereNotExists":  users.WhereNotExists(orders),
				"whereInSub":      users.WhereIn("id", orders),
				"joinSub":         users.JoinSub(orders, "o", "o.user_id", "=", "users.id").WhereEq("active", 1),
				"leftJoinSub":     users.LeftJoinSub(orders, "o", "o.user_id", "=", "users.id"),
				"crossJoinSub":    users.CrossJoinSub(orders, "o"),
				"fromSub":         c.FromSub(orders, "o").Select("o.user_id").Where("o.user_id", ">", 2),
				"integerIn":       users.WhereIntegerInRaw("id", []int{-1, 4, 500}),
				"integerNotIn":    users.WhereIntegerNotInRaw("id", []uint64{2, 4, 8}),
				"prefix":          prefixed.Table("users as u").Select("u.id", "u.name"),
				"whereBetween":    users.WhereBetween("age", 30, 60),
				"whereNotBetween": users.WhereNotBetween("age", 10, 20),
				"lockAll":         users.Select("email").WhereEq("active", 1).LockForUpdate(),
				"distinct":        users.Distinct().Select("id", "name").OrderBy("id"),
				"regexCase":       users.Where("name", "!~", "foo").Where("email", "!~*", "test"),
				"likeSensitive":   users.WhereLike("name", "a%", true),
				"likeNegative":    users.WhereNotLike("name", "a%"),
				"random":          users.InRandomOrder(),
				"page":            users.Select("id", "email").WhereLike("name", "A%").OrderBy("id").Offset(1).Limit(2),
				"single":          users.WhereEq("id", 7).Limit(1),
				"offset":          users.OrderByDesc("id").Offset(4),
				"null":            users.WhereNull("deleted_at").WhereNotIn("id", []int{}),
				"zero":            users.WhereIn("id", []int{}).Limit(0),
				"alias":           c.Table("sales.users as u").Select("u.id as user_id", "u.name").WhereIn("u.id", []int{2, 8}).Limit(2),
				"date":            users.WhereDate("created_at", "=", "2024-01-10").WhereTime("created_at", ">=", "18:20").WhereDatePart("year", "updated_at", "=", 2025),
				"regex":           users.Where("name", "~*", "a.*").Where("name", "not regexp", "b"),
				"group":           users.Select("org_id").GroupBy("org_id").Having("org_id", ">", 1).OrderBy("org_id"),
				"join":            c.Table("users as u").Select("u.id", "o.total").LeftJoin("orders as o", "u.id", "=", "o.user_id"),
				"or":              users.WhereEq("active", 1).WhereGroup(func(q oracle.Query) oracle.Query { return q.Where("id", "<", 5).OrWhere("id", ">", 10) }),
				"lock":            users.WhereEq("id", 1).Limit(1).LockForUpdate(),
				"union":           users.Select("id").Where("id", "<", 2).UnionAll(c.Table("staff").Select("id")).OrderBy("id").Limit(4).Offset(2),
				"nullSafe":        users.WhereNullSafeEquals("a", "x"),
				"text":            users.WhereFullText("body", "sample"),
			}
			if version != "11g" {
				queries["lateral"] = users.JoinLateral(orders, "o", false)
				queries["leftLateral"] = users.JoinLateral(orders, "o", true)
				queries["json"] = users.Select("data->name as name").WhereJSONContainsKey("data->nested->key").WhereJSONLength("data->items", ">", 1)
				queries["notContains"] = users.WhereJSONDoesntContain("data->items", "abc")
				queries["contains"] = users.WhereJSONContains("data->items", []string{"a", "b"})
			}
			if version == "23ai" || version == "26ai" {
				queries["vector"] = c.Table("docs").Select("id").SelectVectorDistance("embedding", []float64{1, 2, 3}, "distance").WhereVectorDistanceLessThan("embedding", []float64{4, 5, 6}, 0.5).OrderByVectorDistance("embedding", []float64{4, 5, 6})
			}
			for name, q := range queries {
				sql, args, err := q.ToSQL()
				check(name, sql, args, err)
			}
			jobs := c.Table("jobs")
			values := []oracle.Values{{"id": 1, "name": "alpha"}, {"name": "beta", "id": 2}}
			statement, binds, err := jobs.InsertSQL(values...)
			check("insert", statement, binds, err)
			statement, binds, err = jobs.UpsertSQL(values, []string{"id"}, []string{"name"})
			check("merge", statement, binds, err)
			statement, binds, err = jobs.InsertOrIgnoreSQL(values...)
			check("ignore", statement, binds, err)
			statement, err = oracle.ProcedureSQL("pkg.run", sql.Named("id", 1), sql.Named("name", 2), sql.Named("cursor", nil))
			check("proc", statement, nil, err)
			if _, ok := cases["jsonUpdate"]; ok {
				statement, binds, err = jobs.WhereEq("id", 7).UpdateSQL(oracle.Values{"settings->theme": true})
				check("jsonUpdate", statement, binds, err)
			}
			ddl, err := c.Schema().CreateSQL("jobs", func(b *oracle.Blueprint) {
				b.ID()
				b.String("name", 50)
				b.JSON("settings").Nullable()
				b.Binary("payload").Nullable()
			})
			if err != nil || len(ddl) == 0 {
				t.Fatal(err)
			}
			check("ddl", ddl[0], nil, nil)
			alter, err := c.Schema().AlterSQL("jobs", func(b *oracle.Blueprint) {
				b.String("label", 50).Nullable()
				b.Date("due").Nullable()
			})
			check("alter", alter, nil, err)
			types, err := c.Schema().CreateSQL("people", func(b *oracle.Blueprint) {
				b.Char("grade", 2)
				b.String("name", 64)
				b.NVarchar2("label", 30)
				b.Text("bio")
				b.UUID("person_id")
				b.ULID("ticket")
				b.IPAddress("address")
				b.MACAddress("mac")
				b.BigInteger("bigval")
				b.Integer("countval")
				b.MediumInteger("midval")
				b.SmallInteger("smallval")
				b.TinyInteger("tinyval")
				b.Float("fraction", 24)
				b.Double("amount")
				b.Decimal("price", 10, 2)
				b.Boolean("active").Default(true)
				b.Year("period").UseCurrent()
				b.Date("started").UseCurrent()
				b.DateTime("logged").UseCurrent()
				b.Time("wake")
				b.TimestampTZ("utc", 6).Nullable()
				b.Timestamps()
				b.SoftDeletes()
			})
			if err != nil || len(types) != 1 {
				t.Fatalf("column types: %v, %v", types, err)
			}
			check("columnTypes", types[0], nil, nil)
			temp, err := c.Schema().CreateSQL("jobs", func(b *oracle.Blueprint) { b.Temporary(); b.Integer("id") })
			if err != nil || len(temp) != 1 {
				t.Fatalf("temporary: %v, %v", temp, err)
			}
			check("temporary", temp[0], nil, nil)
			if len(cases) != 0 {
				t.Errorf("untested PHP cases: %v", cases)
			}
		})
	}
}

func TestInChunks(t *testing.T) {
	for _, n := range []int{1, 999, 1000, 1001, 2000, 5000} {
		values := make([]int, n)
		for i := range values {
			values[i] = i + 1
		}
		q := oracle.DefaultConfig().Table("users").WhereEq("kind", "a")
		for _, not := range []bool{false, true} {
			sub, sep := q.WhereIn("id", values), " or "
			if not {
				sub, sep = q.WhereNotIn("id", values), " and "
			}
			sql, args, err := sub.ToSQL()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(sql, " in (") != (n+999)/1000 || len(args) != n+1 || args[0] != "a" || args[n] != n {
				t.Fatalf("wrong split for %d values", n)
			}
			if n > 1000 && (!strings.Contains(sql, " and (") || !strings.Contains(sql, ")"+sep)) {
				t.Fatalf("ungrouped list of %d", n)
			}
		}
	}
}
