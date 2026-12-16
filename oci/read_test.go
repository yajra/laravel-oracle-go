package oci_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
	"go.yajrabox.com/oracle"
)

func TestLivePaginationColumns(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx)
	c := s.Config()
	c.ServerVersion = "11g"
	q := c.Table("dual").Limit(2)
	want := []oracle.Row{{"dummy": "X"}}
	rows, err := q.Rows(ctx)
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Errorf("legacy projection: %v, %v", rows, err)
	}
	text, err := q.Get[string](ctx)
	if err != nil || !reflect.DeepEqual(text, []string{"X"}) {
		t.Errorf("scalar: %v, %v", text, err)
	}
	for _, legacy := range []oracle.Query{
		q.Select("dummy as rn"),
		q.SelectRaw("'X' as rn"),
		q.Select("dummy as rn").Offset(0),
	} {
		rows, err = legacy.Rows(ctx)
		if err != nil || !reflect.DeepEqual(rows, []oracle.Row{{"rn": "X"}}) {
			t.Errorf("explicit rn: %v, %v", rows, err)
		}
	}
	group := s.Table("dual").GroupLimit(1, "dummy")
	rows, err = group.Rows(ctx)
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Errorf("group projection: %v, %v", rows, err)
	}
	if x, err := group.Select("dummy").Get[string](ctx); err != nil || !reflect.DeepEqual(x, []string{"X"}) {
		t.Errorf("group scalar: %v, %v", x, err)
	}
	real := s.Table("dual").Select("dummy as laravel_row")
	if x, err := real.Rows(ctx); err != nil || !reflect.DeepEqual(x, []oracle.Row{{"laravel_row": "X"}}) {
		t.Errorf("real column: %v, %v", x, err)
	}
}

func TestLiveExists(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx)
	q := s.Table("dual")
	union := q.Select("dummy").UnionAll(q.Select("dummy"))
	for _, tc := range []struct {
		query oracle.Query
		want  bool
	}{
		{q, true},
		{q.WhereEq("dummy", "Z"), false},
		{q.Limit(0), false},
		{q.Offset(1), false},
		{union, true},
		{union.Offset(1), true},
		{union.Offset(2), false},
		{q.GroupBy("dummy").Select("dummy").Having("dummy", "=", "Y"), false},
		{q.WhereLike("dummy", "x%"), true},
	} {
		ok, err := tc.query.Exists(ctx)
		if err != nil || ok != tc.want {
			sql, _, _ := tc.query.ToSQL()
			t.Errorf("exists(%s)=%t expected %t: %v", sql, ok, tc.want, err)
		}
	}
}

func TestLiveNullAndEmptyValues(t *testing.T) {
	ctx := live(t)
	q := oracle.From(ctx).Table("dual").SelectRaw(`cast(null as varchar2(8)) as missing, '' as blank,
		cast(null as number) as num, to_clob(null) as null_text, to_blob(null) as null_bytes,
		empty_blob() as bin, empty_clob() as txt, 42 as quantity, 0.125 as amount`)
	got, err := q.Rows(ctx)
	want := []oracle.Row{{
		"missing": nil, "blank": nil, "num": nil, "null_text": nil, "null_bytes": nil,
		"bin": []byte{}, "txt": "", "quantity": "42", "amount": "0.125",
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("values: %#v, %v", got, err)
	}
	type nullable struct {
		Missing, Blank, NullText *string
		Num                      *int
		NullBytes, Bin           []byte
		Txt                      *string
		Quantity                 int
		Amount                   float64
	}
	x, err := q.First[nullable](ctx)
	if err != nil || x.Missing != nil || x.Blank != nil || x.NullText != nil || x.Num != nil || x.NullBytes != nil || x.Bin == nil || len(x.Bin) != 0 || x.Txt == nil || *x.Txt != "" || x.Quantity != 42 || x.Amount != .125 {
		t.Errorf("typed values: %+v, %v", x, err)
	}
}

func TestLiveCursorValues(t *testing.T) {
	ctx := live(t)
	proc := object(t, ctx, "procedure", `(result out sys_refcursor) as
		begin open result for select level as n, to_clob('row-'||level) as text,
		to_blob(hextoraw('00ff')) as bin, cast(null as varchar2(10)) as missing from dual connect by level <= 25; end;`)
	rows, err := oracle.CallCursor(ctx, proc)
	if err != nil || len(rows) != 25 {
		t.Fatalf("cursor: %d, %v", len(rows), err)
	}
	for _, i := range []int{0, 24} {
		want := oracle.Row{"n": fmt.Sprint(i + 1), "text": fmt.Sprintf("row-%d", i+1), "bin": []byte{0, 255}, "missing": nil}
		if !reflect.DeepEqual(rows[i], want) {
			t.Fatalf("cursor row %d: %#v", i, rows[i])
		}
	}
}

func TestLiveCursorEarlyReturn(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx)
	q := s.Table("dual")
	if err := db.Transaction(ctx, func(tx context.Context) error {
		for row, err := range q.UnionAll(q).Limit(2).Cursor(tx) {
			if err != nil {
				return err
			}
			if row["dummy"] != "X" || len(row) != 1 {
				return fmt.Errorf("cursor: %v", row)
			}
			break
		}
		_, err := q.First[string](tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLivePageLocks(t *testing.T) {
	ctx := live(t)
	name := object(t, ctx, "table", "(id number primary key, label varchar2(30))")
	q := oracle.From(ctx).Table(name)
	if err := q.Insert(ctx, db.Values{"id": 1, "label": "one"}, db.Values{"id": 2, "label": "two"}, db.Values{"id": 3, "label": "three"}); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"11g", "21c"} {
		t.Run(version, func(t *testing.T) {
			c := oracle.From(ctx).Config()
			c.ServerVersion = version
			q := c.Table(name)
			err := db.Transaction(ctx, func(tx context.Context) error {
				_, err := q.Select("label").WhereEq("id", 2).LockForUpdate().First[string](tx)
				if err != nil {
					return err
				}
				labels, err := q.Select("label").Where("id", ">", 0).OrderByDesc("id").Offset(1).Limit(2).LockForUpdate().Get[string](tx)
				if err != nil || !reflect.DeepEqual(labels, []string{"two", "one"}) {
					return fmt.Errorf("ordered lock: %v, %v", labels, err)
				}
				// A second physical session should only be able to lock
				// the row outside the requested page.
				return db.Transaction(db.Outside(tx), func(other context.Context) error {
					lock := q.Select("label").LockRaw("for update nowait")
					if _, err := lock.WhereEq("id", 1).Get[string](other); oracle.ErrorCode(err) != 54 || db.FailureOf(err) != db.LockTimeout {
						return fmt.Errorf("page row should be locked: %v", err)
					}
					if got, err := lock.WhereEq("id", 3).Get[string](other); err != nil || !reflect.DeepEqual(got, []string{"three"}) {
						return fmt.Errorf("unselected row: %v, %v", got, err)
					}
					return nil
				})
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}

func TestLiveAggregates(t *testing.T) {
	ctx := live(t)
	name := object(t, ctx, "table", "(id number primary key, category varchar2(20), status varchar2(20), votes number, score number)")
	q := oracle.From(ctx).Table(name)
	if err := q.Insert(ctx,
		db.Values{"id": 1, "category": "news", "status": "draft", "votes": 10, "score": 20},
		db.Values{"id": 2, "category": "news", "status": "live", "votes": 20, "score": 15},
		db.Values{"id": 3, "category": "news", "status": "live", "votes": 30, "score": 12},
		db.Values{"id": 4, "category": "blog", "status": "live", "votes": 40, "score": 18},
	); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"11g", "21c"} {
		t.Run(version, func(t *testing.T) {
			c := oracle.From(ctx).Config()
			c.ServerVersion = version
			items := c.Table(name + " as items")
			if n, err := items.CountDistinct(ctx, "items.category", "items.status"); err != nil || n != 3 {
				t.Errorf("distinct pair: %d, %v", n, err)
			}
			if n, err := items.CountDistinct(ctx, "category"); err != nil || n != 2 {
				t.Errorf("distinct: %d, %v", n, err)
			}
			if n, err := items.Sum[int64](ctx, "votes"); err != nil || n != 100 {
				t.Errorf("sum: %d, %v", n, err)
			}
			if n, err := items.Avg[float64](ctx, "score"); err != nil || n != 16.25 {
				t.Errorf("average: %v, %v", n, err)
			}
			if n, err := items.Min[int](ctx, "votes"); err != nil || n != 10 {
				t.Errorf("min: %d, %v", n, err)
			}
			if n, err := items.WhereEq("id", -1).Max[*int](ctx, "votes"); err != nil || n != nil {
				t.Errorf("empty max: %v, %v", n, err)
			}
			if n, err := items.WhereEq("id", -1).Sum[int](ctx, "votes"); err != nil || n != 0 {
				t.Errorf("empty sum: %d, %v", n, err)
			}
			if n, err := items.OrderByDesc("items.votes").Offset(1).Limit(2).Sum[int](ctx, "items.votes"); err != nil || n != 50 {
				t.Errorf("limited sum: %d, %v", n, err)
			}
			groups := items.Select("category").SelectRaw("sum(votes) as total").GroupBy("category")
			if n, err := groups.Max[int](ctx, "total"); err != nil || n != 60 {
				t.Errorf("grouped max: %d, %v", n, err)
			}
		})
	}
	update := q.WhereEq("id", 1)
	deltas := map[string]int{"votes": 2, "score": 3}
	extra := db.Values{"status": "incremented"}
	if n, err := update.IncrementEach(ctx, deltas, extra); err != nil || n != 1 || len(extra) != 1 {
		t.Fatalf("increment: %d, %v", n, err)
	}
	if ok, err := update.WhereEq("votes", 12).WhereEq("score", 23).WhereEq("status", "incremented").Exists(ctx); err != nil || !ok {
		t.Fatalf("incremented row: %v", err)
	}
	if n, err := update.DecrementEach(ctx, deltas, db.Values{"status": "decremented"}); err != nil || n != 1 {
		t.Fatalf("decrement: %d, %v", n, err)
	}
	if ok, err := update.WhereEq("votes", 10).WhereEq("score", 20).WhereEq("status", "decremented").Exists(ctx); err != nil || !ok {
		t.Fatalf("decremented row: %v", err)
	}
	if _, err := update.Decrement(ctx, "votes", .5); err != nil {
		t.Fatal(err)
	}
	if n, err := update.Sum[float64](ctx, "votes"); err != nil || n != 9.5 {
		t.Fatalf("fractional amount: %v, %v", n, err)
	}
}

func TestLiveCorrelatedQueries(t *testing.T) {
	ctx := live(t)
	users := object(t, ctx, "table", "(id number primary key, name varchar2(40))")
	scores := object(t, ctx, "table", "(user_id number, score number, status varchar2(20))")
	s := oracle.From(ctx)
	if err := s.Table(users).Insert(ctx, db.Values{"id": 1, "name": "Alice"}, db.Values{"id": 2, "name": "Bob"}, db.Values{"id": 3, "name": "Charlie"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Table(scores).Insert(ctx, db.Values{"user_id": 1, "score": 15, "status": "published"}, db.Values{"user_id": 2, "score": 25, "status": "published"}, db.Values{"user_id": 3, "score": 15, "status": "draft"}); err != nil {
		t.Fatal(err)
	}
	active := s.Table(scores).Select("score", "user_id").WhereEq("status", "published")
	score := active.Select("score").WhereColumn("user_id", "=", "u.id")
	q := s.Table(users + " u")
	got, err := q.WhereBetween(score, 10, 20).OrderBy("id").Pluck[int](ctx, "id")
	if err != nil || !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("between %v: %v", got, err)
	}
	for _, tc := range []struct {
		q oracle.Query
		n int
	}{
		{q.WhereExists(score), 2},
		{q.WhereNotExists(score), 1},
		{q.WhereIn("u.id", active.Select("user_id")), 2},
		{q.JoinSub(active, "a", "a.user_id", "=", "u.id"), 2},
		{q.LeftJoinSub(active, "a", "a.user_id", "=", "u.id"), 3},
		{q.CrossJoinSub(active, "a"), 6},
		{q.JoinLateral(score, "a", false), 2},
		{q.JoinLateral(score, "a", true), 3},
	} {
		if n, err := tc.q.Select("u.id").Count(ctx); err != nil || n != tc.n {
			sql, _, _ := tc.q.ToSQL()
			t.Errorf("count %d want %d: %v (%s)", n, tc.n, err, sql)
		}
	}
	ids := make([]int, 5000)
	for i := range ids {
		ids[i] = i + 2
	}
	if n, err := q.WhereIntegerInRaw("id", ids).Count(ctx); err != nil || n != 2 {
		t.Fatalf("raw IN: %d, %v", n, err)
	}
	if n, err := q.WhereIntegerNotInRaw("id", ids).Count(ctx); err != nil || n != 1 {
		t.Fatalf("raw NOT IN: %d, %v", n, err)
	}
}

func TestLivePaginationExpressions(t *testing.T) {
	ctx := live(t)
	c := oracle.From(ctx).Config()
	c.ServerVersion = "11g"
	q := c.Table("dual").Limit(2)
	for _, tc := range []struct {
		query oracle.Query
		want  oracle.Row
	}{
		{q.SelectRaw("cast(? as varchar2(5)) as label", "X"), oracle.Row{"label": "X"}},
		{q.SelectRaw(`? as "MixedCase"`, "X"), oracle.Row{"mixedcase": "X"}},
		{q.SelectRaw(`? as "rn"`, "X"), oracle.Row{"rn": "X"}},
		{q.SelectRaw("dummy as first_label, ? as second_label", "Y"), oracle.Row{"first_label": "X", "second_label": "Y"}},
		{q.SelectRaw("'as' as word, 'text as label' as label"), oracle.Row{"word": "as", "label": "text as label"}},
		{q.Select("dummy as laravel_row").GroupLimit(1, "dummy"), oracle.Row{"laravel_row": "X"}},
		{q.SelectRaw("dummy as laravel_row, ? as word", "A").GroupLimit(1, "dummy"), oracle.Row{"laravel_row": "X", "word": "A"}},
	} {
		got, err := tc.query.Rows(ctx)
		if err != nil || !reflect.DeepEqual(got, []oracle.Row{tc.want}) {
			stmt, _, _ := tc.query.ToSQL()
			t.Errorf("%s: got %v, expected %v, %v", stmt, got, tc.want, err)
		}
	}
}

func TestLiveInsertUsingAndSimplePages(t *testing.T) {
	ctx := live(t)
	if err := db.From(ctx).Pool().PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	c := oracle.From(ctx).Config()
	source := object(t, ctx, "table", "(id number primary key, label varchar2(40))")
	dest := object(t, ctx, "table", "(item_key number primary key, title varchar2(40))")
	if err := c.Table(source).Insert(ctx, db.Values{"id": 1, "label": "one"}, db.Values{"id": 2, "label": "two"}, db.Values{"id": 3, "label": "three"}, db.Values{"id": 4, "label": "four"}); err != nil {
		t.Fatal(err)
	}
	sub := c.Table(source).Select("id").SelectRaw("label || ? as title", "!").Where("id", "<", 4)
	if n, err := c.Table(dest).InsertUsing(ctx, []string{"item_key", "title"}, sub); err != nil || n != 3 {
		t.Fatalf("insert-select: %d, %v", n, err)
	}
	for _, version := range []string{"11g", "21c"} {
		c.ServerVersion = version
		q := c.Table(dest).Select("title").OrderBy("item_key")
		for i, want := range [][]string{{"one!", "two!"}, {"three!"}, {}} {
			result, err := q.SimplePaginate[string](ctx, pagination.Page{Number: i + 1, Size: 2})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(result.Items(), want) || result.HasMorePages() != (i == 0) || result.CurrentPage() != i+1 {
				t.Fatalf("%s page %d: %v, more=%t", version, i+1, result.Items(), result.HasMorePages())
			}
		}
	}
}
