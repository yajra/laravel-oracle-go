// Package bootstrap configures the example application's driver and API.
package bootstrap

import (
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.yajrabox.com/oracle"
	"go.yajrabox.com/oracle/oci"
)

func Options() laravel.Options {
	return laravel.Options{
		Drivers:   []db.Driver{oci.Driver},
		Packages:  []laravel.Package{oracle.New()},
		Configure: oracle.Configure,
		Routes: laravel.Routes{API: func(router *routing.Router, _ *config.Config) {
			router.Get("/oracle", oracleStatus)
		}},
	}
}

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
