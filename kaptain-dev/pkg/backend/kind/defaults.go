// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package kind

import "time"

const (
	DefaultWorkerMemoryMiB = 1536
	DefaultWorkerSwapMiB   = 128

	maxSimulatedCPUs      = 4096
	maxSimulatedMemoryGiB = 65536

	joinTimeout    = 2 * time.Minute
	tokenTTL       = joinTimeout + time.Minute
	cleanupTimeout = 20 * time.Second
)
