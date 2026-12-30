// Command titan-fixer files T.I.T.A.N's needs_owner alerts as Forgejo tickets
// and works them with Ithaca in Workshop. See docs/fixer.md.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/wizard815/titan/internal/fixer"
)

func main() {
	cfg, err := fixer.FromEnv(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	f := fixer.New(cfg)
	switch {
	case len(os.Args) == 3 && os.Args[1] == "run":
		n, err := strconv.Atoi(os.Args[2])
		if err != nil {
			log.Fatal("usage: titan-fixer run <ticket number>")
		}
		if err := f.Work(context.Background(), n); err != nil {
			log.Fatal(err)
		}
	case len(os.Args) == 2 && os.Args[1] == "serve":
		if cfg.Secret == "" {
			log.Fatal("set TITAN_FIXER_SECRET")
		}
		addr := os.Getenv("TITAN_FIXER_LISTEN")
		if addr == "" {
			addr = ":8191"
		}
		srv := &http.Server{Addr: addr, Handler: f.Handler(), ReadHeaderTimeout: 10 * time.Second}
		log.Fatal(srv.ListenAndServe())
	default:
		log.Fatal("usage: titan-fixer serve | titan-fixer run <ticket number>")
	}
}
