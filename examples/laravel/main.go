// Command oracle-demo serves a loopback-only Oracle health endpoint.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"

	"example.com/oracle-demo/bootstrap"
	laravel "go.laravel.com"
)

func main() {
	port := flag.Int("port", 18353, "local HTTP port")
	flag.Parse()
	if err := serve(fmt.Sprintf("127.0.0.1:%d", *port)); err != nil {
		log.Fatal(err)
	}
}

func serve(address string) error {
	app, err := laravel.New(bootstrap.Options())
	if err != nil {
		return err
	}
	defer app.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return app.Serve(ctx, address)
}
