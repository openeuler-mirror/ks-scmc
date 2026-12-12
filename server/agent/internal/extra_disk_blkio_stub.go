//go:build !linux
// +build !linux

package internal

import (
	pb "scmc/rpc/pb/container"
)

// 非 Linux 环境下（如 Windows 开发机）跳过 blkio 限速实现。
func applyExtraDiskBlkioLimits(containerID, containerUUID string, newDisks, prevDisks []*pb.ContainerDisk) error {
	return nil
}

