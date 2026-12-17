package main

import (
	"os"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/mailhooks"
)

func registerMailHooks(app core.App) error {
	config, err := mailhooks.ConfigFromEnvironment(os.Getenv)
	if err != nil {
		return err
	}
	return mailhooks.Register(app, config)
}
