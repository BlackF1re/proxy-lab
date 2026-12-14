package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/BlackF1re/proxy-lab/check"

	"github.com/BlackF1re/proxy-lab/app"
)

func main() {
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
	application.Run()
}
