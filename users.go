package oracle

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/db"
)

// Users implements auth.Users for an Oracle table. The zero value uses
// users.id, users.email, password and remember_token. U is the application's
// user model. Register it with laravel.Users[U](oracle.Users[U]{}).
type Users[U auth.Authenticatable] struct {
	Table, Key, Username string
}

func (p Users[U]) query(ctx context.Context) Query {
	return From(ctx).Table(cmp.Or(p.Table, "users"))
}

func (p Users[U]) byID(ctx context.Context, id string) Query {
	return p.query(ctx).WhereEq(cmp.Or(p.Key, "id"), id)
}

// Find reads from the writer so a password change invalidates old sessions
// even when the application's read replicas are behind.
func (p Users[U]) Find(ctx context.Context, id string) (*U, error) {
	user, err := p.byID(ctx, id).First[U](db.Writer(ctx))
	return auth.Found(&user, err)
}

// FindForLogin finds the account. Laravel verifies the password hash.
func (p Users[U]) FindForLogin(ctx context.Context, login string) (*U, error) {
	return p.RetrieveByCredentials(ctx, Values{cmp.Or(p.Username, "email"): login})
}

// FindByEmail finds the account for a password reset, independent of Username.
func (p Users[U]) FindByEmail(ctx context.Context, email string) (*U, error) {
	return p.RetrieveByCredentials(ctx, Values{"email": email})
}

// RetrieveByCredentials matches every non-password credential without
// regard to case. Supply application-defined field names. Empty credentials
// and password-only input cannot select an arbitrary account.
func (p Users[U]) RetrieveByCredentials(ctx context.Context, credentials Values) (*U, error) {
	var q Query
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		if strings.Contains(strings.ToLower(name), "password") {
			continue
		}
		if !simpleName.MatchString(name) {
			return nil, errors.New("oracle: invalid credential column")
		}
		if q.table == "" {
			q = p.query(ctx)
		}
		q = q.WhereFold(name, credentials[name])
	}
	if q.table == "" {
		return nil, nil
	}
	user, err := q.First[U](db.Writer(ctx))
	return auth.Found(&user, err)
}

// UpdatePassword persists the hash Laravel generated and refreshes the
// caller's model only after the update and read both succeed.
func (p Users[U]) UpdatePassword(ctx context.Context, user *U, hash string) error {
	q := p.byID(ctx, (*user).AuthIdentifier())
	fresh, err := db.TransactionValue(ctx, func(tx context.Context) (U, error) {
		if err := saveCredential(tx, q, "password", hash); err != nil {
			var zero U
			return zero, err
		}
		return q.First[U](tx)
	})
	if err == nil {
		*user = fresh
	}
	return err
}

// UpdateRememberToken rotates the token without touching updated_at.
func (p Users[U]) UpdateRememberToken(ctx context.Context, user *U, token string) error {
	return saveCredential(ctx, p.byID(ctx, (*user).AuthIdentifier()), "remember_token", token)
}

func saveCredential(ctx context.Context, q Query, column, value string) error {
	n, err := q.Update(ctx, Values{column: value})
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	return nil
}
