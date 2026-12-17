package main

import (
	"os"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/novaworkers"
)

func registerNovaWorkers(app core.App) {
	novaworkers.Register(app, os.Getenv("NOVABASE_WORKERS") == "1")
}
