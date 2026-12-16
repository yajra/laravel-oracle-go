# Oracle for Laravel for Go

Use Oracle as a default or named database in [Laravel for Go v0.3.0](https://github.com/laravel/go-framework/tree/v0.3.0). The module ports the Oracle behavior of [Laravel OCI8 at 033cbd6](https://github.com/yajra/laravel-oci8/tree/033cbd6b0cb4aba11f04101544e376ceeaab7ba1). Laravel owns the connection pools, transactions and query listeners. The `oci` adapter uses [godror](https://github.com/godror/godror) and Oracle Client.

## Local installation

Use Go 1.27+, a C compiler, CGO and an Oracle Client or Instant Client library matching the architecture of your application. To use a local checkout before the first release, run these commands from a Laravel for Go application.

```sh
git clone https://github.com/yajra/laravel-oracle-go.git ../laravel-oracle-go
go mod edit -replace=go.yajrabox.com/oracle=../laravel-oracle-go
go get go.yajrabox.com/oracle@v0.0.0
```

Add the following imports and registrations to `bootstrap/app.go`. Preserve the application's existing drivers, packages and configuration.

```go
import (
    laravel "go.laravel.com"
    "go.laravel.com/db"
    "go.yajrabox.com/oracle"
    "go.yajrabox.com/oracle/oci"
)

func Options() laravel.Options {
    return laravel.Options{
        Drivers: []db.Driver{oci.Driver},
        Packages: []laravel.Package{oracle.New()},
        Configure: oracle.Configure,
    }
}
```

Use an Oracle URL such as `DATABASE_URL=oracle://user:password@127.0.0.1:1521/FREEPDB1` with percent-encoded credentials, or use the Laravel OCI8 variables below. For this second form, `oracle.Configure` defines the connection before Laravel resolves `DB_CONNECTION`. If you have your own Configure callback, call `oracle.Configure(cfg, env)` inside it.

```dotenv
DB_CONNECTION=oracle
DB_HOST=127.0.0.1
DB_PORT=1521
DB_SERVICE_NAME=FREEPDB1
DB_USERNAME=app
DB_PASSWORD=
DB_SERVER_VERSION=26ai
```

Set `OCI_LIB_DIR` if the loader needs the Oracle Client library directory. Use `DB_DATABASE` for a SID with no service name, or `DB_TNS` for an explicit connect descriptor or TNS alias. The default compatibility level is 11g. Configure the server version you target. Set `DB_PREFIX` and `DB_SCHEMA_PREFIX` for qualified tables. Leave them empty for the DUAL example.

## Query from a handler

```go
func oracleStatus(r *web.Request) *web.Response {
    type Result struct {
        Dummy string `json:"dummy"`
    }
    rows, err := oracle.From(r).Table("dual").Get[Result](r)
    if err != nil {
        return web.Text("Oracle unavailable").WithStatus(503)
    }
    return web.JSON(rows)
}
```

Import `go.laravel.com/web` for this handler. A user with CREATE SESSION can read DUAL. The response is `[{"dummy":"X"}]`.

The framework exposes a driver interface and has built-in SQL generators for PostgreSQL, MySQL, MariaDB and SQLite. Use `oracle.From(ctx).Table("users")` for Oracle quoting, pagination, JSON, vectors and large IN lists. `db.SelectOne[int](ctx, "select ? + ? from dual", 19, 23)` and `db.Transaction` work directly. Simple `db.Table("DUAL")` calls need exact identifier case. The framework's generic limit, schema, model and migration SQL can use syntax that Oracle rejects.

```go
type User struct {
    ID int64
    Email string
}

users, err := oracle.From(ctx).Table("users").
    Select("id", "email").
    WhereLike("name", "A%").
    OrderBy("id").Offset(1).Limit(2).
    Get[User](ctx)
```

Builders are immutable. `ToSQL()` returns SQL with question marks, ordered bindings and an error. The connector converts placeholders to Oracle positions while preserving quoted literals and comments. Use raw methods only with trusted SQL and pass values separately.

## Verification

Run `go mod tidy -diff`, `go vet ./...` and `go test -race ./...` with `GOWORK=off`. Set `ORACLE_TEST_URL` to a dedicated disposable schema to enable live tests. Without it the Oracle integration tests skip. The default suite reads `testdata/php.json` without PHP. To regenerate the reference, run `php testdata/reference.php /path/to/laravel-oci8/vendor/autoload.php` with Laravel 13 installed at the linked revision.

## License

[MIT](LICENSE.md)
