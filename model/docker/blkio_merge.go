package docker

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func blkioThrottlePath(containerID, fileBase string) string {
	return filepath.Join("/sys/fs/cgroup/blkio/docker", containerID, fileBase)
}

// applyBlkioBpsPatch 按行写入 blkio.throttle.*_bps_device：
// 每次 write 仅写一行 "major:minor bps\n"（bps=0 表示删除该设备条目）。
// 注意：此类 cgroup 文件通常不支持一次写入多行（可能只处理第一行）。
func applyBlkioBpsPatch(containerID, fileBase string, patch map[string]int64) error {
	if len(patch) == 0 {
		return nil
	}
	path := blkioThrottlePath(containerID, fileBase)
	if _, err := os.Stat(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, dev := range keys {
		line := fmt.Sprintf("%s %d\n", strings.TrimSpace(dev), patch[dev])
		// 每个设备单独 write 一次，确保内核逐条处理
		if _, err := f.WriteString(line); err != nil {
			return err
		}
	}
	return nil
}

// MergeBlkioThrottleBpsPatches 在容器 blkio cgroup 中合并读写 BPS 限速条目（按设备）。
// patch 的 key 为 "major:minor"，value 为每秒字节数；0 表示去掉该设备限速。
func MergeBlkioThrottleBpsPatches(containerID string, readPatch, writePatch map[string]int64) error {
	if err := applyBlkioBpsPatch(containerID, "blkio.throttle.read_bps_device", readPatch); err != nil {
		return err
	}
	return applyBlkioBpsPatch(containerID, "blkio.throttle.write_bps_device", writePatch)
}
