package internal

import (
	pb "scmc/rpc/pb/container"
	"scmc/model/litedb"
	"strings"
)

func toOutDiskConfigs(disks []*pb.ContainerDisk) []litedb.ContainerDiskConfig {
	if len(disks) == 0 {
		return nil
	}
	out := make([]litedb.ContainerDiskConfig, 0, len(disks))
	for _, d := range disks {
		if d == nil {
			continue
