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
		}
		name := strings.TrimSpace(d.Name)
		mp := strings.TrimSpace(d.MountPoint)
		if name == "" && mp == "" {
			continue
		}
		out = append(out, litedb.ContainerDiskConfig{
			Name:       name,
			MountPoint: mp,
			SizeMB:     d.SizeMb,
			DiskRbw:    d.DiskRbw,
			DiskWbw:    d.DiskWbw,
		})
	}
	return out
}

func fromOutDiskConfigs(disks []litedb.ContainerDiskConfig) []*pb.ContainerDisk {
	if len(disks) == 0 {
		return nil
	}
	out := make([]*pb.ContainerDisk, 0, len(disks))
	for _, d := range disks {
		name := strings.TrimSpace(d.Name)
		mp := strings.TrimSpace(d.MountPoint)
		if name == "" && mp == "" {
			continue
		}
		out = append(out, &pb.ContainerDisk{
			Name:       name,
			MountPoint: mp,
			SizeMb:     d.SizeMB,
			DiskRbw:    d.DiskRbw,
			DiskWbw:    d.DiskWbw,
		})
	}
	return out
}

