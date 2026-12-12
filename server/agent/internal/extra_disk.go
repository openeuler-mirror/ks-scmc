package internal

import (
	"context"
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	log "github.com/sirupsen/logrus"

	pb "scmc/rpc/pb/container"
	"scmc/model/docker"
)

const (
	extraDiskBaseDir = "/var/lib/ks-scmc/extra-disks"
)

var extraDiskNameRe = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

func sanitizeExtraDiskName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "disk"
	}
	return extraDiskNameRe.ReplaceAllString(name, "_")
}

func getExtraDiskDir(containerUUID string) string {
	return filepath.Join(extraDiskBaseDir, containerUUID)
}

func GetExtraDiskImageFilePath(containerUUID string, diskName string) string {
	diskName = sanitizeExtraDiskName(diskName)
	return filepath.Join(getExtraDiskDir(containerUUID), diskName+".img")
}

// GetExtraDiskMountPoint 获取额外磁盘镜像挂载点路径（host path）
func GetExtraDiskMountPoint(containerUUID string, diskName string) string {
	diskName = sanitizeExtraDiskName(diskName)
	return filepath.Join(getExtraDiskDir(containerUUID), diskName+".mnt")
}
