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
