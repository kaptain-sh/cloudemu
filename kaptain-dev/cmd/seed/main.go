// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/klog/v2"

	"github.com/kaptain-sh/cloudemu/kaptain-dev/cmd/seed/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer klog.Flush()
	if err := app.Run(ctx); err != nil {
		klog.ErrorS(err, "Initialize AWS fixtures")
		os.Exit(1)
	}
}
