package oci_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"go.laravel.com/db"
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
