package oracle_test

import (
	"fmt"

	"go.yajrabox.com/oracle"
)

func ExampleConfig_Table() {
	cfg := oracle.DefaultConfig()
	cfg.ServerVersion = "21c"
	waiting := cfg.Table("jobs").WhereEq("status", "ready")
	sql, args, err := waiting.Select("id", "title").OrderBy("id").Limit(2).ToSQL()
	if err != nil {
		panic(err)
	}
	fmt.Println(sql)
	fmt.Println(args)
	// Output:
	// select /*+ FIRST_ROWS(2) */ "ID", "TITLE" from "JOBS" where "STATUS" = ? order by "ID" asc offset 0 rows fetch next 2 rows only
	// [ready]
}

func ExampleSchema_AlterSQL() {
	schema := oracle.DefaultConfig().Schema()
	statements, err := schema.AlterSQL("jobs", func(t *oracle.Blueprint) {
		t.Integer("attempts").Default(0)
		t.Timestamp("finished_at", 6).Nullable()
	})
	if err != nil {
		panic(err)
	}
	for _, sql := range statements {
		fmt.Println(sql)
	}
	// Output:
	// alter table "JOBS" add ( "ATTEMPTS" number(10,0) default '0' not null )
	// alter table "JOBS" add ( "FINISHED_AT" timestamp(6) null )
}
