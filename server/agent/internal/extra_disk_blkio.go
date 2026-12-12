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
	return int64(math.Round(float64(mbps) * 1024 * 1024))
}

func loopDeviceMajorMinorKey(loopDevPath string) (string, error) {
	var st syscall.Stat_t
