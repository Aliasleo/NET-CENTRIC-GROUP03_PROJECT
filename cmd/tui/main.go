package main

import (
	"log"

	"mangahub/internal/config"
	"mangahub/internal/tui"
)

func main() {
	cfg := config.Load()

	app, err := tui.NewApp(cfg)
	if err != nil {
		log.Fatalf("[tui] failed to initialize application: %v", err)
	}
	if err := app.Run(); err != nil {
		log.Fatalf("[tui] runtime error: %v", err)
	}
}
