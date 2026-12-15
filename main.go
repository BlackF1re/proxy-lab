package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/BlackF1re/proxy-lab/check"

	"github.com/BlackF1re/proxy-lab/app"
)

func main() {
	// Production defaults to continuous catalog on every platform. Explicit
	// round mode remains available for controlled diagnostic experiments.
	if os.Getenv("PROXY_LAB_ENGINE")=="" && os.Getenv("SUB_CHECK_LOCAL_INPUT")=="" { _=os.Setenv("PROXY_LAB_ENGINE","catalog") }
	if check.CatalogEngineEnabled(){check.ApplyCatalogBackgroundPriority()}
	catalogImport := flag.Bool("catalog-import", false, "Refresh the experimental persistent source catalog once, without probing nodes or publishing")
	application := app.New(fmt.Sprintf("%s-%s", Version, CurrentCommit))
	slog.Info(fmt.Sprintf("Версия: %s-%s", Version, CurrentCommit))

	initialize := application.Initialize
	if *catalogImport {
		initialize = application.InitializeCatalog
	}
	if err := initialize(); err != nil {
		slog.Error(fmt.Sprintf("Ошибка инициализации: %v", err))
		os.Exit(1)
	}

	if *catalogImport {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := check.RefreshLabCatalog(ctx); err != nil {
			slog.Error("Catalog refresh failed", "error", err)
			os.Exit(1)
		}
		return
	}
	ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
	defer stop()
	done:=make(chan struct{})
	go func(){application.Run();close(done)}()
	select{
	case <-done:return
	case <-ctx.Done():
		shutdown,cancel:=context.WithTimeout(context.Background(),25*time.Second)
		defer cancel()
		if err:=application.Shutdown(shutdown);err!=nil{slog.Warn("Graceful shutdown deadline reached","error",err)}
	}
}
