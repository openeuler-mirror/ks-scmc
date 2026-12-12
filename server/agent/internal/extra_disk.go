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

// EnsureExtraDiskMounted 创建并挂载额外磁盘镜像（若已存在则确保挂载存在）。
// sizeMB: 磁盘大小（MB），仅在首次创建时生效。
// 返回：挂载点目录（host path）
func EnsureExtraDiskMounted(containerUUID string, diskName string, sizeMB float64) (string, error) {
	if containerUUID == "" {
		return "", fmt.Errorf("container uuid empty")
	}

	diskName = sanitizeExtraDiskName(diskName)
	if diskName == "" {
		return "", fmt.Errorf("disk name empty")
	}

	baseDir := getExtraDiskDir(containerUUID)
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		return "", fmt.Errorf("create extra disk base dir failed: %v", err)
	}

	imageFile := GetExtraDiskImageFilePath(containerUUID, diskName)
	if _, err := os.Stat(imageFile); os.IsNotExist(err) {
		// 复用 loop_device.go 的 createUpperImage/mountUpperImage 逻辑：创建 ext4 镜像并挂载
		// 这里不与容器 overlay upper 软链绑定，仅作为普通数据盘挂载点。
		if _, err := createDiskImageFile(imageFile, sizeMB); err != nil {
			return "", err
		}
	}

	mountPoint := GetExtraDiskMountPoint(containerUUID, diskName)
	if err := mountUpperImage(imageFile, mountPoint); err != nil {
		_ = detachLoopDevice(imageFile)
		return "", err
	}
	return mountPoint, nil
}

// ResizeExtraDiskImage 离线调整已存在额外数据盘镜像大小（与根分区 UpdateContainerDiskLimit / resizeUpperImage 同源逻辑）。
func ResizeExtraDiskImage(containerID, containerUUID, diskName string, newSizeMB float64) error {
	if containerID == "" {
		return fmt.Errorf("container id empty")
	}
	cli, err := docker.Client()
	if err != nil {
		return fmt.Errorf("获取 Docker 客户端失败: %v", err)
	}
	info, err := cli.ContainerInspect(context.Background(), containerID)
	if err != nil {
		return fmt.Errorf("获取容器信息失败: %v", err)
	}
	if info.State != nil && info.State.Running {
		return fmt.Errorf("容器正在运行中，无法修改额外磁盘大小")
	}
	imageFile := GetExtraDiskImageFilePath(containerUUID, diskName)
	mountPoint := GetExtraDiskMountPoint(containerUUID, diskName)
	return resizeLoopbackExt4Image(imageFile, mountPoint, newSizeMB)
}

func createDiskImageFile(imageFile string, sizeMB float64) (string, error) {
	// 复用 loop_device.go 的 createUpperImage 思路，但不依赖 containerID 规则。
	if sizeMB <= 0 {
		return "", fmt.Errorf("invalid disk size: %.2f", sizeMB)
	}

	// 如果文件已存在，直接返回
	if _, err := os.Stat(imageFile); err == nil {
		return imageFile, nil
	}

	// 确保父目录存在
	if err := os.MkdirAll(filepath.Dir(imageFile), 0755); err != nil {
		return "", fmt.Errorf("create dir failed: %v", err)
	}

	// 使用 truncate + mkfs.ext4 创建稀疏文件并格式化
	// 依赖均为系统工具，与现有 disklimit 一致
	if err := runCmd("truncate", "-s", fmt.Sprintf("%.0fM", sizeMB), imageFile); err != nil {
		return "", err
	}
	if err := runCmd("mkfs.ext4", "-F", imageFile); err != nil {
		_ = os.Remove(imageFile)
		return "", err
	}
	return imageFile, nil
}

func runCmd(name string, args ...string) error {
	// 放在单独函数，便于统一错误格式
	cmd := exec.Command(name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("run %s %v failed: %v, output=%s", name, args, err, string(output))
	}
	return nil
}

// EnsureExtraDiskImagesMountedForUUID 将指定容器 UUID 目录下所有 *.img 挂回对应 *.mnt（宿主机重启后 loop 丢失）
func EnsureExtraDiskImagesMountedForUUID(containerUUID string) error {
	containerUUID = strings.TrimSpace(containerUUID)
	if containerUUID == "" {
		return nil
	}
	dir := getExtraDiskDir(containerUUID)
	entries, err := ioutil.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read extra-disks dir %s: %w", dir, err)
	}
	var lastErr error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".img") {
			continue
		}
		diskStem := strings.TrimSuffix(e.Name(), ".img")
		imageFile := filepath.Join(dir, e.Name())
		mountPoint := GetExtraDiskMountPoint(containerUUID, diskStem)
		if err := mountUpperImage(imageFile, mountPoint); err != nil {
			log.Warnf("EnsureExtraDiskImagesMounted uuid=%s img=%s err=%v", containerUUID, imageFile, err)
			lastErr = err
		}
	}
	return lastErr
}

// EnsureExtraDiskImagesMountedForAll 扫描 /var/lib/ks-scmc/extra-disks 下各容器 UUID 子目录并恢复挂载（Agent 启动时调用，与 EnsureDiskLimitMountedForAll 同类）
func EnsureExtraDiskImagesMountedForAll() {
	entries, err := ioutil.ReadDir(extraDiskBaseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		log.Warnf("Read extra-disks base dir failed: %v", err)
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		uuid := e.Name()
		if err := EnsureExtraDiskImagesMountedForUUID(uuid); err != nil {
			log.Warnf("EnsureExtraDiskImagesMountedForUUID uuid=%s err=%v", uuid, err)
		}
	}
}

// RemoveContainerExtraDisksData 删除容器整目录 extra-disks/<UUID>（先卸载 *.mnt、detach *.img 的 loop）
func RemoveContainerExtraDisksData(containerUUID string) {
	containerUUID = strings.TrimSpace(containerUUID)
	if containerUUID == "" {
		return
	}
	dir := getExtraDiskDir(containerUUID)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return
	}
	entries, err := ioutil.ReadDir(dir)
	if err != nil {
		log.Warnf("RemoveContainerExtraDisksData read dir=%s err=%v", dir, err)
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mnt") {
			continue
		}
		mp := filepath.Join(dir, e.Name())
		if ok, _ := isMountPoint(mp); ok {
			if err := unmountUpperImage(mp); err != nil {
				log.Warnf("RemoveContainerExtraDisksData umount %s err=%v", mp, err)
			}
		}
		_ = os.RemoveAll(mp)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".img") {
			continue
		}
		img := filepath.Join(dir, e.Name())
		if err := detachLoopDevice(img); err != nil {
			log.Warnf("RemoveContainerExtraDisksData detach %s err=%v", img, err)
		}
		_ = os.Remove(img)
	}
	if err := os.RemoveAll(dir); err != nil {
		log.Warnf("RemoveContainerExtraDisksData RemoveAll %s err=%v", dir, err)
	}
}

// CleanupRemovedExtraDiskHostFiles 从配置中移除的额外盘：卸载宿主机挂载点、detach loop、删除 .img/.mnt
func CleanupRemovedExtraDiskHostFiles(containerUUID string, newDisks, prevDisks []*pb.ContainerDisk) {
	containerUUID = strings.TrimSpace(containerUUID)
	if containerUUID == "" || len(prevDisks) == 0 {
		return
	}
	kept := make(map[string]struct{})
	for _, d := range newDisks {
		if d == nil {
			continue
		}
		kept[sanitizeExtraDiskName(d.Name)] = struct{}{}
	}
	for _, d := range prevDisks {
		if d == nil {
			continue
		}
		san := sanitizeExtraDiskName(d.Name)
		if _, ok := kept[san]; ok {
			continue
		}
		mp := GetExtraDiskMountPoint(containerUUID, d.Name)
		img := GetExtraDiskImageFilePath(containerUUID, d.Name)
		if ok, _ := isMountPoint(mp); ok {
			if err := unmountUpperImage(mp); err != nil {
				log.Warnf("CleanupRemovedExtraDiskHostFiles umount %s err=%v", mp, err)
			}
		}
		_ = os.RemoveAll(mp)
		if err := detachLoopDevice(img); err != nil {
			log.Warnf("CleanupRemovedExtraDiskHostFiles detach %s err=%v", img, err)
		}
		_ = os.Remove(img)
	}
}

