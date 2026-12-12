package internal

import (
	pb "scmc/rpc/pb/container"
	"sort"
	"strings"
)

func isOfflineStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "created", "exited", "dead", "maintenance":
		return true
	default:
		return false
	}
}

// disksStructureEqual 仅比较名称、挂载点、容量；读写限速变更不要求离线。
func disksStructureEqual(a, b []*pb.ContainerDisk) bool {
	normalize := func(in []*pb.ContainerDisk) []pb.ContainerDisk {
		out := make([]pb.ContainerDisk, 0, len(in))
		for _, d := range in {
			if d == nil {
				continue
			}
			name := strings.TrimSpace(d.Name)
			mp := strings.TrimSpace(d.MountPoint)
			if name == "" && mp == "" {
				continue
			}
			out = append(out, pb.ContainerDisk{
				Name:       name,
				MountPoint: mp,
				SizeMb:     d.SizeMb,
			})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out
	}

	aa := normalize(a)
	bb := normalize(b)
	if len(aa) != len(bb) {
		return false
	}
	for i := range aa {
		if aa[i].Name != bb[i].Name || aa[i].MountPoint != bb[i].MountPoint || aa[i].SizeMb != bb[i].SizeMb {
			return false
		}
	}
	return true
}

func disksEqual(a, b []*pb.ContainerDisk) bool {
	normalize := func(in []*pb.ContainerDisk) []pb.ContainerDisk {
		out := make([]pb.ContainerDisk, 0, len(in))
		for _, d := range in {
			if d == nil {
				continue
			}
			name := strings.TrimSpace(d.Name)
			mp := strings.TrimSpace(d.MountPoint)
			if name == "" && mp == "" {
				continue
			}
			out = append(out, pb.ContainerDisk{
				Name:       name,
				MountPoint: mp,
				SizeMb:     d.SizeMb,
				DiskRbw:    d.DiskRbw,
				DiskWbw:    d.DiskWbw,
			})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out
	}

	aa := normalize(a)
	bb := normalize(b)
	if len(aa) != len(bb) {
		return false
	}
	for i := range aa {
		if aa[i].Name != bb[i].Name || aa[i].MountPoint != bb[i].MountPoint || aa[i].SizeMb != bb[i].SizeMb ||
			aa[i].DiskRbw != bb[i].DiskRbw || aa[i].DiskWbw != bb[i].DiskWbw {
			return false
		}
	}
	return true
}

func mountsFromDisks(containerUUID string, disks []*pb.ContainerDisk) ([]*pb.Mount, error) {
	if len(disks) == 0 {
		return nil, nil
	}
	out := make([]*pb.Mount, 0, len(disks))
	for _, d := range disks {
		if d == nil {
			continue
		}
		name := strings.TrimSpace(d.Name)
		mp := strings.TrimSpace(d.MountPoint)
		if name == "" || mp == "" {
			continue
		}
		hostMountPoint, err := EnsureExtraDiskMounted(containerUUID, name, d.SizeMb)
		if err != nil {
			return nil, err
		}
		out = append(out, &pb.Mount{
			Type:      "bind",
			Source:    hostMountPoint,
			Target:    mp,
			ReadOnly:  false,
			Consistency: "",
		})
	}
	return out, nil
}

