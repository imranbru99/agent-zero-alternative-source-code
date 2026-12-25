// Command server runs the whole application from one binary.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/app"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/web"
)

func main() {
	demo := flag.Bool("demo", false, "load demo accounts and sample data into an empty database")
	flag.Parse()
	cfg, err := platform.LoadConfig()
	if err != nil {
		log.Fatal(err)
	}
	cfg.Demo = *demo
	a, err := platform.New(cfg, app.Brand, web.FS)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Setup(ctx, a); err != nil {
		log.Fatal(err)
	}
	if err := a.EnsureAdmin(os.Getenv("ADMIN_EMAIL"), os.Getenv("ADMIN_PASSWORD")); err != nil {
		log.Fatal(err)
	}
	if *demo {
		if err := a.SeedDemo(app.Seed); err != nil {
			log.Fatal(err)
		}
	}
	srv := &http.Server{Addr: cfg.Addr, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(c) != nil {
			_ = srv.Close()
		}
	}()
	slog.Info("listening", "url", cfg.BaseURL)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	_ = a.DB.Close()
}
