//go:build linux
// +build linux

package internal

import (
	"fmt"
	"math"
	"syscall"

	log "github.com/sirupsen/logrus"

	pb "scmc/rpc/pb/container"
	"scmc/model/docker"
)

func mbpsToBpsBytes(mbps int64) int64 {
