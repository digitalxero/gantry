package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"gantry/internal/gantry"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app, err := gantry.New().WithArgs(os.Args[1:]...).Build(ctx)
	if err == nil {
		err = app.Run(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gantry:", err)
		os.Exit(1)
	}
}
