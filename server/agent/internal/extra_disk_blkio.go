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
	if err := syscall.Stat(loopDevPath, &st); err != nil {
		return "", err
	}
	rd := uint64(st.Rdev)
	maj := (rd & 0x00000000000fff00) >> 8
	maj |= (rd & 0xfffff00000000000) >> 32
	min := (rd & 0x00000000000000ff)
	min |= (rd & 0x00000000fff00000) >> 12
	return fmt.Sprintf("%d:%d", maj, min), nil
}

func extraDiskLoopDeviceKey(containerUUID, diskName string) (string, error) {
	img := GetExtraDiskImageFilePath(containerUUID, diskName)
	loopDev, err := getLoopDeviceInfo(img)
	if err != nil || loopDev == "" {
		return "", err
	}
	return loopDeviceMajorMinorKey(loopDev)
}

func diskNameNorm(name string) string {
	return sanitizeExtraDiskName(name)
}

// applyExtraDiskBlkioLimits 按数据盘 loop 块设备写入 blkio throttle；与根盘 ResourceLimit 的全局限速合并共存。
// prevDisks 可为 nil；用于删除已移除数据盘对应条目。
func applyExtraDiskBlkioLimits(containerID, containerUUID string, newDisks, prevDisks []*pb.ContainerDisk) error {
	if containerID == "" || containerUUID == "" {
		return nil
	}
	log.Infof("applyExtraDiskBlkioLimits start containerID=%s uuid=%s new=%d prev=%d", containerID, containerUUID, len(newDisks), len(prevDisks))

	readPatch := make(map[string]int64)
	writePatch := make(map[string]int64)

	newNames := make(map[string]struct{})
	for _, d := range newDisks {
		if d == nil {
			continue
		}
		newNames[diskNameNorm(d.Name)] = struct{}{}
	}

	for _, d := range prevDisks {
		if d == nil {
			continue
		}
		if _, ok := newNames[diskNameNorm(d.Name)]; ok {
			continue
		}
		key, err := extraDiskLoopDeviceKey(containerUUID, d.Name)
		if err != nil || key == "" {
			log.Warnf("applyExtraDiskBlkioLimits prevDiskKey empty name=%s uuid=%s err=%v", d.Name, containerUUID, err)
			continue
		}
		log.Infof("applyExtraDiskBlkioLimits removeDisk name=%s key=%s", d.Name, key)
		readPatch[key] = 0
		writePatch[key] = 0
	}

	for _, d := range newDisks {
		if d == nil {
			continue
		}
		key, err := extraDiskLoopDeviceKey(containerUUID, d.Name)
		if err != nil || key == "" {
			log.Debugf("extra disk blkio skip name=%s uuid=%s err=%v", d.Name, containerUUID, err)
			log.Warnf("applyExtraDiskBlkioLimits newDiskKey empty name=%s uuid=%s err=%v", d.Name, containerUUID, err)
			continue
		}
		log.Infof("applyExtraDiskBlkioLimits newDisk name=%s key=%s rbw=%d wbw=%d", d.Name, key, d.DiskRbw, d.DiskWbw)
		if d.DiskRbw > 0 {
			readPatch[key] = mbpsToBpsBytes(d.DiskRbw)
		} else {
			readPatch[key] = 0
		}
		if d.DiskWbw > 0 {
			writePatch[key] = mbpsToBpsBytes(d.DiskWbw)
		} else {
			writePatch[key] = 0
		}
	}

	if len(readPatch) == 0 && len(writePatch) == 0 {
		log.Infof("applyExtraDiskBlkioLimits done no patches containerID=%s uuid=%s", containerID, containerUUID)
		return nil
	}
	log.Infof("applyExtraDiskBlkioLimits merge patches containerID=%s uuid=%s readPatch=%d writePatch=%d", containerID, containerUUID, len(readPatch), len(writePatch))
	if err := docker.MergeBlkioThrottleBpsPatches(containerID, readPatch, writePatch); err != nil {
		log.Warnf("applyExtraDiskBlkioLimits merge failed containerID=%s uuid=%s err=%v", containerID, containerUUID, err)
		return err
	}
	log.Infof("applyExtraDiskBlkioLimits done containerID=%s uuid=%s", containerID, containerUUID)
	return nil
}
