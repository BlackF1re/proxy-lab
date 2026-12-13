package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/BlackF1re/proxy-lab/app"
)

func main() {
	application := app.New(fmt.Sprintf("%s-%s", Version, CurrentCommit))
	slog.Info(fmt.Sprintf("Версия: %s-%s", Version, CurrentCommit))

	if err := application.Initialize(); err != nil {
		slog.Error(fmt.Sprintf("Ошибка инициализации: %v", err))
		os.Exit(1)
	}

	application.Run()
}
