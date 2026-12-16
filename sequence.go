package oracle

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// SequenceOptions defaults to a sequence beginning at 1 with increment 1.
type SequenceOptions struct {
	Min, Max, Start, Increment int
	NoCache                    bool
}

func (o SequenceOptions) sql(name string) string {
	sql := fmt.Sprintf("create sequence %s minvalue %d", name, cmp.Or(o.Min, 1))
	if o.Max != 0 {
		sql += fmt.Sprintf(" maxvalue %d", o.Max)
	}
	sql += fmt.Sprintf(" start with %d increment by %d", cmp.Or(o.Start, 1), cmp.Or(o.Increment, 1))
	if o.NoCache {
		sql += " nocache"
	}
	return sql
}

func (s Schema) CreateSequence(ctx context.Context, name string, opts SequenceOptions) error {
	return executeDDL(ctx, opts.sql(s.cfg.object(name)))
}
func (s Schema) DropSequence(ctx context.Context, name string) error {
	err := executeDDL(ctx, "drop sequence "+s.cfg.object(name))
	if ErrorCode(err) == 2289 {
		return nil
	}
	return err
}

func (s Schema) HasSequence(ctx context.Context, sequence string) (bool, error) {
	conn, err := database(ctx)
	if err != nil {
		return false, err
	}
	owner, name := s.cfg.physical(sequence)
	n, err := conn.Writer().SelectOne[int](ctx, "select count(*) from all_sequences where sequence_owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and sequence_name=?", owner, name)
	return n > 0, err
}
func (s Schema) NextValue(ctx context.Context, name string) (int64, error) {
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	return conn.Writer().SelectOne[int64](ctx, "select "+s.cfg.object(name)+".nextval from dual")
}

// CurrentValue is session-local. Use a transaction to pair it with NextValue.
func (s Schema) CurrentValue(ctx context.Context, name string) (int64, error) {
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	n, err := conn.Writer().SelectOne[int64](ctx, "select "+s.cfg.object(name)+".currval from dual")
	if ErrorCode(err) == 8002 || ErrorCode(err) == 2289 {
		return 0, nil
	}
	return n, err
}

func incrementTrigger(table, column, trigger, sequence string) string {
	return "create trigger " + trigger + " before insert on " + table + " for each row begin if :new." + column + " is null then select " + sequence + ".nextval into :new." + column + " from dual; end if; end;"
}

// CreateAutoIncrementTrigger fills a null key from an existing sequence.
// All object names use the same prefix and owner rules as CreateSequence.
func (s Schema) CreateAutoIncrementTrigger(ctx context.Context, table, column, trigger, sequence string) error {
	if table == "" || column == "" || trigger == "" || sequence == "" {
		return errors.New("oracle: a trigger needs table, column, trigger and sequence names")
	}
	return executeDDL(ctx, incrementTrigger(s.cfg.object(table), quote(column), s.cfg.object(trigger), s.cfg.object(sequence)))
}

func (s Schema) HasTrigger(ctx context.Context, name string) (bool, error) {
	return s.has(ctx, name, "select count(*) from all_triggers where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and trigger_name=?")
}

// DropTrigger is idempotent. Leave the associated sequence intact.
func (s Schema) DropTrigger(ctx context.Context, name string) error {
	if name == "" {
		return errors.New("oracle: missing trigger name")
	}
	err := executeDDL(ctx, "drop trigger "+s.cfg.object(name))
	if ErrorCode(err) == 4080 {
		return nil
	}
	return err
}

// Only remove a generated sequence when the matching table trigger actually
// depends on it. An unrelated sequence with the same conventional name survives.
func (s Schema) autoSequence(ctx context.Context, conn *sql.Conn, table, physical string) (string, error) {
	var col string
	err := conn.QueryRowContext(ctx, `select cc.column_name from user_constraints c
		join user_cons_columns cc on cc.constraint_name=c.constraint_name and cc.table_name=c.table_name
		where c.constraint_type='P' and c.table_name=? and cc.position=1`, physical).Scan(&col)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	seq, trg := s.cfg.serialObject(table, col, "seq"), s.cfg.serialObject(table, col, "trg")
	bare := func(name string) string { return strings.Trim(name[strings.LastIndexByte(name, '.')+1:], "\"") }
	var n int
	err = conn.QueryRowContext(ctx, `select count(*) from user_dependencies d join user_triggers t on t.trigger_name=d.name
		where d.type='TRIGGER' and d.referenced_type='SEQUENCE' and d.referenced_owner=user
		and t.table_name=? and d.name=? and d.referenced_name=?`, physical, bare(trg), bare(seq)).Scan(&n)
	if err != nil || n == 0 {
		return "", err
	}
	return seq, nil
}
