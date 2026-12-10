//go:build linux
// +build linux

package docker

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"syscall"
	"strings"
)

// 与 agent internal/loop_device.go upperImageBaseDir 一致
const ksScmcUpperImageDir = "/var/lib/ks-scmc/upper-images"

func upperImageFileForContainer(containerID string) string {
	return filepath.Join(ksScmcUpperImageDir, containerID+".img")
}

// BlkioDeviceKeyForUpperImageLoop 根分区为 loop+ext4 镜像时，返回 upper.img 当前关联 loop 的 major:minor（如 7:0）。
// 无 losetup 关联则 ("", nil)。用于根盘 disk_rbw/disk_wbw 与「纯 loop」环境对齐。
func BlkioDeviceKeyForUpperImageLoop(containerID string) (string, error) {
	img := upperImageFileForContainer(containerID)
	cmd := exec.Command("losetup", "-j", img)
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	out := strings.TrimSpace(string(output))
	if out == "" {
		return "", nil
	}
	line := strings.TrimSpace(strings.Split(out, "\n")[0])
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", nil
	}
	loopDev := fields[0]
	if strings.HasSuffix(loopDev, ":") {
		loopDev = loopDev[:len(loopDev)-1]
	}
	var st syscall.Stat_t
	if err := syscall.Stat(loopDev, &st); err != nil {
		return "", err
	}
	rd := uint64(st.Rdev)
	maj := (rd & 0x00000000000fff00) >> 8
	maj |= (rd & 0xfffff00000000000) >> 32
	min := (rd & 0x00000000000000ff)
	min |= (rd & 0x00000000fff00000) >> 12
	return fmt.Sprintf("%d:%d", maj, min), nil
}
