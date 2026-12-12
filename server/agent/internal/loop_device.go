package internal

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	log "github.com/sirupsen/logrus"

	"scmc/model/docker"
)

const (
	upperImageBaseDir = "/var/lib/ks-scmc/upper-images"
)

// CheckAvailableSpace 检查底层文件系统的可用空间
// 返回可用空间（MB）和错误
func CheckAvailableSpace(path string, requiredMB float64) (float64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("获取文件系统信息失败: %v", err)
	}

	// 计算可用空间（MB）
	// Bavail: 非特权用户可用的空闲块数
	// Bsize: 文件系统块大小
	availableBytes := uint64(stat.Bavail) * uint64(stat.Bsize)
	availableMB := float64(availableBytes) / (1024 * 1024)

	if availableMB < requiredMB {
		return availableMB, fmt.Errorf("底层文件系统空间不足: 可用 %.2f MB, 需要 %.2f MB", availableMB, requiredMB)
	}

	return availableMB, nil
}

// initUpperImageBaseDir 初始化 upper 镜像文件基础目录
func initUpperImageBaseDir() error {
	if err := os.MkdirAll(upperImageBaseDir, 0755); err != nil {
		return fmt.Errorf("创建磁盘限制设备基础目录失败: %v", err)
	}
	return nil
}

// GetUpperImageFilePath 获取容器的 upper 镜像文件路径
func GetUpperImageFilePath(containerID string) string {
	return filepath.Join(upperImageBaseDir, containerID+".img")
}

// GetUpperImageMountPoint 获取容器的 upper 镜像文件挂载点路径（host path）
func GetUpperImageMountPoint(containerID string) string {
	return filepath.Join(upperImageBaseDir, containerID+".mnt")
}

// getLoopDevices 获取与指定镜像文件关联的所有 loop device
func getLoopDevices(imageFile string) ([]string, error) {
	cmd := exec.Command("losetup", "-j", imageFile)
	output, err := cmd.Output()
	if err != nil {
		// 如果没有找到 loop device，返回空字符串
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("查询 loop device 失败: %v", err)
	}

	outputStr := strings.TrimSpace(string(output))
	if outputStr == "" {
		return nil, nil
	}

	lines := strings.Split(outputStr, "\n")
	var devices []string

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// 每行格式类似: /dev/loop0: [0000]:123456 (/path/to/file.img)
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		loopDev := fields[0]
		if strings.HasSuffix(loopDev, ":") {
			loopDev = loopDev[:len(loopDev)-1]
		}
		devices = append(devices, loopDev)
	}

	return devices, nil
}

// getLoopDeviceInfo 获取单个 loop device 信息
// 如果存在多个 loop device 关联到同一个镜像文件，返回第一条，并打印告警日志。
func getLoopDeviceInfo(imageFile string) (string, error) {
	devices, err := getLoopDevices(imageFile)
	if err != nil {
		return "", err
	}
	if len(devices) == 0 {
		return "", nil
	}
	if len(devices) > 1 {
		log.Warnf("Same image file has more than on loop device, use first record, file=%s devices=%v", imageFile, devices)
	}
	return devices[0], nil
}

// createUpperImage 创建 upper 镜像文件
// sizeMB: 磁盘大小限制，单位 MB
// 返回: upper 镜像文件路径
func createUpperImage(containerID string, sizeMB float64) (string, error) {
	if err := initUpperImageBaseDir(); err != nil {
		return "", err
	}

	imageFile := GetUpperImageFilePath(containerID)

	// 检查文件是否已存在
	if _, err := os.Stat(imageFile); err == nil {
		// 文件已存在，检查是否已关联 loop device
		loopDev, err := getLoopDeviceInfo(imageFile)
		if err != nil {
			log.Errorf("Get related loop device failed: %v", err)
			return "", err
		}
		if loopDev != "" {
			log.Infof("Disk image existed: %s", imageFile)
			return imageFile, nil
		}
		// 文件存在但未关联，删除旧文件
		if err := os.Remove(imageFile); err != nil {
			log.Warnf("Delete old disk image failed: %v", err)
		}
	}

	// 创建稀疏文件: truncate -s 5120M upper.img
	cmd := exec.Command("truncate", "-s", fmt.Sprintf("%.0fM", sizeMB), imageFile)
	if err := cmd.Run(); err != nil {
		log.Errorf("Create disk image failed: cmd=%v err=%v", cmd, err)
		return "", fmt.Errorf("创建磁盘限制镜像失败: %v", err)
	}

	// 格式化文件系统: mkfs.ext4 -F upper.img
	cmd = exec.Command("mkfs.ext4", "-F", imageFile)
	if err := cmd.Run(); err != nil {
		os.Remove(imageFile) // 清理文件
		return "", fmt.Errorf("格式化文件系统失败: %v", err)
	}

	log.Infof("Create disk image succeed: %s (size: %.2f MB)", imageFile, sizeMB)
	return imageFile, nil
}

// mountUpperImage 挂载 upper 镜像文件到指定目录
func mountUpperImage(imageFile, mountPoint string) error {
	// 确保挂载点目录存在
	if err := os.MkdirAll(mountPoint, 0755); err != nil {
		return fmt.Errorf("创建挂载点目录失败: %v", err)
	}

	// 检查是否已经挂载
	if isMounted, _ := isMountPoint(mountPoint); isMounted {
		log.Infof("Mountpoint %s existed", mountPoint)
		return nil
	}

	// 关联 loop device（如果还没有关联）
	loopDev, err := getLoopDeviceInfo(imageFile)
	if err != nil {
		return err
	}

	if loopDev == "" {
		// 关联 loop device: losetup -f imageFile
		// 注意：losetup -f 会自动分配一个空闲的 loop device 并关联文件
		// 但 -f 选项不会输出 loop device 路径，需要使用 -j 查询
		cmd := exec.Command("losetup", "-f", imageFile)
		if err := cmd.Run(); err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				return fmt.Errorf("关联 loop device 失败: %v, stderr: %s", err, string(exitErr.Stderr))
			}
			return fmt.Errorf("关联 loop device 失败: %v", err)
		}
		// 查询关联的 loop device
		loopDev, err = getLoopDeviceInfo(imageFile)
		if err != nil {
			return fmt.Errorf("查询关联的 loop device 失败: %v", err)
		}
		if loopDev == "" {
			return fmt.Errorf("无法获取关联的 loop device，文件可能未正确关联")
		}
	}

	// 验证 loop device 是否存在
	if _, err := os.Stat(loopDev); err != nil {
		return fmt.Errorf("loop device 不存在: %s, err: %v", loopDev, err)
	}

	// 挂载: mount -t ext4 /dev/loopX mountPoint
	// 注意：如果文件系统已经格式化，直接挂载即可
	cmd := exec.Command("mount", "-t", "ext4", loopDev, mountPoint)
	output, err := cmd.CombinedOutput()
	if err != nil {
		// 输出详细的错误信息以便调试
		errMsg := fmt.Sprintf("Mount disk image failed: loopDev=%s, mountPoint=%s, err=%v, output=%s",
			loopDev, mountPoint, err, string(output))
		log.Errorf(errMsg)
		return fmt.Errorf("挂载磁盘限制镜像失败: %v", err)
	}

	log.Infof("Mount container upper file succeed, %s (loop device: %s) to %s", imageFile, loopDev, mountPoint)
	return nil
}

// isMountPoint 检查路径是否是挂载点
func isMountPoint(path string) (bool, error) {
	cmd := exec.Command("findmnt", "-n", "-o", "TARGET", path)
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(string(output)) != "", nil
}

// EnsureDiskLimitMounted 确保指定容器的磁盘限制挂载已恢复（用于宿主机重启后 loop device 丢失的场景）
func EnsureDiskLimitMounted(containerID string) error {
	imageFile := GetUpperImageFilePath(containerID)
	if _, err := os.Stat(imageFile); os.IsNotExist(err) {
		return nil // 无磁盘限制，无需处理
	}
	mountPoint := GetUpperImageMountPoint(containerID)
	if err := mountUpperImage(imageFile, mountPoint); err != nil {
		return fmt.Errorf("恢复磁盘限制挂载失败 container=%s: %w", containerID, err)
	}
	return nil
}

// EnsureDiskLimitMountedForAll 扫描所有磁盘限制镜像并恢复挂载（用于 Agent 启动时，解决宿主机重启后 --restart=always 容器无法启动的问题）
func EnsureDiskLimitMountedForAll() {
	entries, err := ioutil.ReadDir(upperImageBaseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		log.Warnf("Read upper-images dir failed: %v", err)
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".img") {
			continue
		}
		containerID := strings.TrimSuffix(e.Name(), ".img")
		if err := EnsureDiskLimitMounted(containerID); err != nil {
			log.Warnf("EnsureDiskLimitMounted container=%s err=%v", containerID, err)
		}
	}
}

// unmountUpperImage 卸载 upper 镜像文件
func unmountUpperImage(mountPoint string) error {
	cmd := exec.Command("umount", mountPoint)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("卸载 upper 镜像文件失败: %v", err)
	}

	log.Infof("Umount upper image file succeed: %s", mountPoint)
	return nil
}

// detachLoopDevice 分离 loop device
func detachLoopDevice(imageFile string) error {
	devices, err := getLoopDevices(imageFile)
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		return nil // 没有关联的 loop device
	}

	var lastErr error
	for _, loopDev := range devices {
		cmd := exec.Command("losetup", "-d", loopDev)
		if err := cmd.Run(); err != nil {
			log.Warnf("Detach loop device failed: %s (file: %s) err=%v", loopDev, imageFile, err)
			lastErr = err
			continue
		}
		log.Infof("Detach loop device succeed: %s (file: %s)", loopDev, imageFile)
	}

	if lastErr != nil {
		return fmt.Errorf("Detach part of loop device failed: %v", lastErr)
	}

	return nil
}

// cleanupResizeResources 清理 resize 操作中的资源（恢复挂载、分离 loop device）
func cleanupResizeResources(imageFile, mountPoint string, wasMounted, createdLoop bool) {
	if wasMounted {
		mountUpperImage(imageFile, mountPoint)
	}
	if createdLoop {
		detachLoopDevice(imageFile)
	}
}

// expandFilesystem 扩容文件系统
func expandFilesystem(imageFile, loopDev string, newSizeMB float64) error {
	cmd := exec.Command("truncate", "-s", fmt.Sprintf("%.0fM", newSizeMB), imageFile)
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Errorf("Change image disk size failed: cmd=truncate -s %.0fM %s err=%v output=%s", newSizeMB, imageFile, err, string(output))
		return fmt.Errorf("调整磁盘限制文件大小失败: %v, output: %s", err, string(output))
	}

	// 通知内核重新读取 loop 设备大小，否则 resize2fs 仍然看到旧的设备容量
	cmd = exec.Command("losetup", "-c", loopDev)
	output, err = cmd.CombinedOutput()
	if err != nil {
		log.Errorf("Refresh loop device size failed: cmd=losetup -c %s err=%v output=%s", loopDev, err, string(output))
		return fmt.Errorf("刷新 loop 设备大小失败: %v", err)
	}

	// resize2fs 要求先运行 e2fsck -fp 检查并自动修复文件系统
	cmd = exec.Command("e2fsck", "-fp", loopDev)
	output, err = cmd.CombinedOutput()
	if err != nil {
		// e2fsck -p 可能返回非零退出码（如发现并修复了错误），但这不是致命错误
		// 退出码含义：0=无错误，1=已修复错误，2=需要重启，4=未修复错误，8=操作错误，16=用法错误
		// 只有退出码 >= 4 才是真正的错误
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode := exitErr.ExitCode()
			if exitCode >= 4 {
				log.Errorf("Run e2fsck check failed: cmd=e2fsck -fp %s exitCode=%d output=%s", loopDev, exitCode, string(output))
				return fmt.Errorf("e2fsck 检查文件系统失败: exit code %d, output: %s", exitCode, string(output))
			}
			// exitCode 1-3 表示已修复或需要重启，这是正常的
			log.Infof("Run e2fsck finished: cmd=e2fsck -fp %s exitCode=%d output=%s", loopDev, exitCode, string(output))
		} else {
			log.Warnf("Run e2fsck finished: cmd=e2fsck -fp %s err=%v output=%s", loopDev, err, string(output))
		}
	}

	cmd = exec.Command("resize2fs", loopDev)
	output, err = cmd.CombinedOutput()
	if err != nil {
		log.Errorf("Resize file system failed: cmd=resize2fs %s err=%v output=%s", loopDev, err, string(output))
		return fmt.Errorf("扩展文件系统大小失败: %v, output: %s", err, string(output))
	}
	return nil
}

// shrinkFilesystem 缩容文件系统
func shrinkFilesystem(imageFile, loopDev string, newSizeMB float64) error {
	// resize2fs 要求先运行 e2fsck -fp 检查并自动修复文件系统
	cmd := exec.Command("e2fsck", "-fp", loopDev)
	output, err := cmd.CombinedOutput()
	if err != nil {
		// e2fsck -p 可能返回非零退出码（如发现并修复了错误），但这不是致命错误
		// 退出码含义：0=无错误，1=已修复错误，2=需要重启，4=未修复错误，8=操作错误，16=用法错误
		// 只有退出码 >= 4 才是真正的错误
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode := exitErr.ExitCode()
			if exitCode >= 4 {
				log.Errorf("Run e2fsck check failed: cmd=e2fsck -fp %s exitCode=%d output=%s", loopDev, exitCode, string(output))
				return fmt.Errorf("e2fsck 检查文件系统失败: exit code %d, output: %s", exitCode, string(output))
			}
			// exitCode 1-3 表示已修复或需要重启，这是正常的
			log.Infof("Run e2fsck check finished: cmd=e2fsck -fp %s exitCode=%d output=%s", loopDev, exitCode, string(output))
		} else {
			log.Warnf("Run e2fsck check finished: cmd=e2fsck -fp %s err=%v output=%s", loopDev, err, string(output))
		}
	}

	cmd = exec.Command("resize2fs", loopDev, fmt.Sprintf("%.0fM", newSizeMB))
	output, err = cmd.CombinedOutput()
	if err != nil {
		log.Errorf("Shrink file system failed: cmd=resize2fs %s %.0fM err=%v output=%s", loopDev, newSizeMB, err, string(output))
		return fmt.Errorf("收缩文件系统大小失败: %v, output: %s", err, string(output))
	}

	cmd = exec.Command("truncate", "-s", fmt.Sprintf("%.0fM", newSizeMB), imageFile)
	output, err = cmd.CombinedOutput()
	if err != nil {
		log.Errorf("Shrink file system failed: cmd=truncate -s %.0fM %s err=%v output=%s", newSizeMB, imageFile, err, string(output))
		return fmt.Errorf("收缩磁盘限制文件大小失败: %v, output: %s", err, string(output))
	}
	return nil
}

// getFSSizeMBForMountOrImage 优先已挂载的挂载点 statfs，否则通过镜像关联的 loop 设备读 dumpe2fs。
func getFSSizeMBForMountOrImage(mountPoint, imageFile string) (totalMB, usedMB float64, err error) {
	if t, u, err := getFSSizeMBByStatfs(mountPoint); err == nil {
		return t, u, nil
	}
	loopDev, err := getLoopDeviceInfo(imageFile)
	if err != nil {
		return 0, 0, fmt.Errorf("获取 loop device 失败: %v", err)
	}
	if loopDev == "" {
		return 0, 0, fmt.Errorf("未关联 loop device: %s", imageFile)
	}
	return getExt4FSSizeMB(loopDev)
}

// resizeLoopbackExt4Image 调整 loop 挂载的 ext4 镜像大小（根盘 upper 与额外数据盘共用逻辑）。
func resizeLoopbackExt4Image(imageFile, mountPoint string, newSizeMB float64) error {
	if _, err := os.Stat(imageFile); os.IsNotExist(err) {
		return fmt.Errorf("磁盘镜像文件不存在: %s", imageFile)
	}

	wasMounted, err := isMountPoint(mountPoint)
	if err != nil {
		return fmt.Errorf("检查磁盘镜像挂载状态失败: %v", err)
	}

	loopDev, createdLoop, err := ensureLoopDevice(imageFile)
	if err != nil {
		if wasMounted {
			mountUpperImage(imageFile, mountPoint)
		}
		return err
	}

	fsTotalMB, fsUsedMB, err := getFSSizeMBForMountOrImage(mountPoint, imageFile)
	if err != nil {
		cleanupResizeResources(imageFile, mountPoint, wasMounted, createdLoop)
		return fmt.Errorf("获取文件系统信息失败: %v", err)
	}
	log.Infof("File system info: total size: %.2f MB, used size: %.2f MB, file: %s", fsTotalMB, fsUsedMB, imageFile)

	if wasMounted {
		if err := unmountUpperImage(mountPoint); err != nil {
			return fmt.Errorf("卸载磁盘镜像失败: %v", err)
		}
	}

	if newSizeMB == fsTotalMB {
		log.Infof("Disk size not changed")
		cleanupResizeResources(imageFile, mountPoint, wasMounted, createdLoop)
		return nil
	}

	if newSizeMB > fsTotalMB {
		availableMB, err := CheckAvailableSpace(filepath.Dir(imageFile), newSizeMB)
		if err != nil {
			cleanupResizeResources(imageFile, mountPoint, wasMounted, createdLoop)
			return err
		}
		log.Infof("Underlying filesystem available space: %.2f MB, required: %.2f MB", availableMB, newSizeMB)
	}

	if newSizeMB <= fsUsedMB {
		cleanupResizeResources(imageFile, mountPoint, wasMounted, createdLoop)
		return fmt.Errorf("请求的磁盘大小(%.2f MB)小于已使用空间(%.2f MB)，无法缩小", newSizeMB, fsUsedMB)
	}

	if newSizeMB > fsTotalMB {
		if err := expandFilesystem(imageFile, loopDev, newSizeMB); err != nil {
			cleanupResizeResources(imageFile, mountPoint, wasMounted, createdLoop)
			return err
		}
	} else {
		if err := shrinkFilesystem(imageFile, loopDev, newSizeMB); err != nil {
			cleanupResizeResources(imageFile, mountPoint, wasMounted, createdLoop)
			return err
		}
	}

	if wasMounted {
		if err := mountUpperImage(imageFile, mountPoint); err != nil {
			if createdLoop {
				detachLoopDevice(imageFile)
			}
			return fmt.Errorf("重新挂载磁盘镜像失败: %v", err)
		}
	}

	if createdLoop {
		if err := detachLoopDevice(imageFile); err != nil {
			log.Warnf("Detach loop device failed: %v", err)
		}
	}

	log.Infof("Change loopback image size succeed, image size: %s (%.2f MB -> %.2f MB), used size %.2f MB", imageFile, fsTotalMB, newSizeMB, fsUsedMB)
	return nil
}

// resizeUpperImage 调整 upper 镜像文件大小
func resizeUpperImage(containerID string, newSizeMB float64) error {
	imageFile := GetUpperImageFilePath(containerID)
	if _, err := os.Stat(imageFile); os.IsNotExist(err) {
		return fmt.Errorf("磁盘限制镜像文件不存在: %s", imageFile)
	}
	mountPoint := GetUpperImageMountPoint(containerID)
	return resizeLoopbackExt4Image(imageFile, mountPoint, newSizeMB)
}

// ensureLoopDevice 确保给定镜像文件有可用的 loop device
// 返回：loopDev 路径、是否临时创建的 loop 设备、错误
func ensureLoopDevice(imageFile string) (string, bool, error) {
	// 优先使用已存在的 loop device
	loopDev, err := getLoopDeviceInfo(imageFile)
	if err != nil {
		return "", false, err
	}
	if loopDev != "" {
		return loopDev, false, nil
	}

	// 没有关联，则创建新的 loop device
	cmd := exec.Command("losetup", "-f", imageFile)
	if err := cmd.Run(); err != nil {
		return "", false, fmt.Errorf("关联 loop device 失败: %v", err)
	}

	loopDev, err = getLoopDeviceInfo(imageFile)
	if err != nil || loopDev == "" {
		return "", false, fmt.Errorf("查询新关联的 loop device 失败: %v", err)
	}

	return loopDev, true, nil
}

// getFSSizeMB 获取容器磁盘的已用/总空间（MB）。
// 优先使用 statfs 读取挂载点（与 df 一致），失败时回退到 dumpe2fs 读取设备（用于未挂载场景）。
func getFSSizeMB(containerID string) (totalMB, usedMB float64, err error) {
	// 优先用 statfs 读挂载点（与 df 一致），失败再回退 dumpe2fs（容器未挂载场景）
	mountPoint := GetUpperImageMountPoint(containerID)
	if fsTotalMB, fsUsedMB, err := getFSSizeMBByStatfs(mountPoint); err == nil {
		return fsTotalMB, fsUsedMB, nil
	}

	// 回退：用 dumpe2fs 读取 loop device
	blockFile := GetUpperImageFilePath(containerID)
	loopDev, err := getLoopDeviceInfo(blockFile)
	if err != nil || loopDev == "" {
		return 0, 0, fmt.Errorf("获取 loop device 失败: %v", err)
	}
	return getExt4FSSizeMB(loopDev)
}

// getFSSizeMBByStatfs 通过 statfs(2) 读取挂载点的总大小和已用空间（单位：MB），与 df 一致。
// 使用内核实时统计，避免 dumpe2fs 在挂载时超级块中 Free blocks 未及时更新导致的偏差。
func getFSSizeMBByStatfs(mountPoint string) (totalMB, usedMB float64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(mountPoint, &stat); err != nil {
		return 0, 0, fmt.Errorf("statfs 失败: %v", err)
	}
	// 与 df 一致：总容量 = Blocks * Bsize，已用 = (Blocks - Bavail) * Bsize（Bavail 为对非 root 可用块数，已用含保留块）
	blockSize := uint64(stat.Bsize)
	if blockSize == 0 {
		blockSize = 4096
	}
	totalBytes := stat.Blocks * blockSize
	usedBytes := (stat.Blocks - stat.Bavail) * blockSize
	const mb = 1024 * 1024
	totalMB = float64(totalBytes) / mb
	usedMB = float64(usedBytes) / mb
	return totalMB, usedMB, nil
}

// getExt4FSSizeMB 通过 dumpe2fs 读取 ext4 设备的总大小和已用空间（单位：MB）。
// 注意：文件系统挂载时超级块中的 Free blocks 不会实时更新，可能滞后，导致已用空间偏小。
// 若挂载点可用，应优先使用 getFSSizeMBByStatfs(mountPoint) 以与 df 一致。
func getExt4FSSizeMB(loopDev string) (totalMB, usedMB float64, err error) {
	cmd := exec.Command("dumpe2fs", "-h", loopDev)
	output, err := cmd.Output()
	if err != nil {
		return 0, 0, fmt.Errorf("执行 dumpe2fs 失败: %v", err)
	}

	var blockSize, blockCount, freeBlocks int64
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "Block size:") {
			fmt.Sscanf(line, "Block size: %d", &blockSize)
		} else if strings.HasPrefix(line, "Block count:") {
			fmt.Sscanf(line, "Block count: %d", &blockCount)
		} else if strings.HasPrefix(line, "Free blocks:") {
			fmt.Sscanf(line, "Free blocks: %d", &freeBlocks)
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, fmt.Errorf("解析 dumpe2fs 输出失败: %v", err)
	}
	if blockSize <= 0 || blockCount <= 0 {
		return 0, 0, fmt.Errorf("从 dumpe2fs 获取到的块信息无效: blockSize=%d blockCount=%d", blockSize, blockCount)
	}
	if freeBlocks < 0 {
		freeBlocks = 0
	}

	totalBytes := blockCount * blockSize
	usedBlocks := blockCount - freeBlocks
	if usedBlocks < 0 {
		usedBlocks = 0
	}
	usedBytes := usedBlocks * blockSize

	totalMB = float64(totalBytes) / (1024 * 1024)
	usedMB = float64(usedBytes) / (1024 * 1024)
	return totalMB, usedMB, nil
}

// setupContainerDiskLimit 为容器设置磁盘大小限制
// 核心流程:
// 1. truncate -s 10G upper.img
// 2. mkfs.ext4 -F upper.img
// 3. 将 upper.img 通过 loop device 挂载到 mnt_point 目录
// 4. 在 mnt_point 目录里创建 diff 和 work 目录
// 5. 将容器的 upper_dir 的 diff 和 work 目录软链接到 loop device 里的 diff 和 work
func setupContainerDiskLimit(containerID string, sizeMB float64) error {
	// 获取容器的 overlayfs upper 层路径
	upperDir, err := getContainerUpperDir(containerID)
	if err != nil {
		return fmt.Errorf("获取容器 upper 层路径失败: %v", err)
	}

	// 创建 upper 镜像文件
	imageFile, err := createUpperImage(containerID, sizeMB)
	if err != nil {
		return err
	}

	// 获取挂载点路径
	mountPoint := GetUpperImageMountPoint(containerID)

	// 挂载 loop device 到 mnt_point
	if err := mountUpperImage(imageFile, mountPoint); err != nil {
		detachLoopDevice(imageFile)
		return fmt.Errorf("挂载磁盘镜像文件失败: %v", err)
	}

	// 在 mnt_point 目录里创建 diff 和 work 目录
	diffDir := filepath.Join(mountPoint, "diff")
	workDir := filepath.Join(mountPoint, "work")
	if err := os.MkdirAll(diffDir, 0755); err != nil {
		unmountUpperImage(mountPoint)
		detachLoopDevice(imageFile)
		return fmt.Errorf("创建磁盘镜像配置目录失败: %v", err)
	}
	if err := os.MkdirAll(workDir, 0755); err != nil {
		unmountUpperImage(mountPoint)
		detachLoopDevice(imageFile)
		return fmt.Errorf("创建磁盘镜像配置目录失败: %v", err)
	}

	// 删除原有的 diff 和 work 目录（如果存在），准备创建软链接
	upperDiffDir := upperDir
	upperWorkDir := filepath.Join(upperDir, "../work")

	// 强制删除，确保目录完全删除
	if err := os.RemoveAll(upperDiffDir); err != nil {
		log.Warnf("Delete image diff file failed: %v", err)
	}
	if err := os.RemoveAll(upperWorkDir); err != nil {
		log.Warnf("Delete image upper file failed: %v", err)
	}

	// 创建软链接：upper_dir/diff -> mnt_point/diff
	if err := os.Symlink(diffDir, upperDiffDir); err != nil {
		unmountUpperImage(mountPoint)
		detachLoopDevice(imageFile)
		return fmt.Errorf("创建磁盘镜像配置链接失败: %v", err)
	}

	// 创建软链接：upper_dir/work -> mnt_point/work
	if err := os.Symlink(workDir, upperWorkDir); err != nil {
		// 清理已创建的软链接
		os.Remove(upperDiffDir)
		unmountUpperImage(mountPoint)
		detachLoopDevice(imageFile)
		return fmt.Errorf("创建 work 软链接失败: %v", err)
	}

	log.Infof("Setup disk limit succeed: container=%s upperDir=%s mountPoint=%s", containerID, upperDir, mountPoint)
	return nil
}

// removeContainerDiskLimit 移除容器的磁盘大小限制
func removeContainerDiskLimit(containerID string) error {
	imageFile := GetUpperImageFilePath(containerID)
	mountPoint := GetUpperImageMountPoint(containerID)

	// 检查文件是否存在
	if _, err := os.Stat(imageFile); os.IsNotExist(err) {
		// 文件不存在，说明没有设置磁盘限制
		return nil
	}

	// 获取容器的 upper 层路径，恢复软链接
	upperDir, err := getContainerUpperDir(containerID)
	if err == nil {
		upperDiffDir := filepath.Join(upperDir, "diff")
		upperWorkDir := filepath.Join(upperDir, "work")

		// 删除软链接
		if err := os.Remove(upperDiffDir); err != nil {
			log.Warnf("Delete diff soft link failed: %v", err)
		}
		if err := os.Remove(upperWorkDir); err != nil {
			log.Warnf("Delete work soft link failed: %v", err)
		}

		// 重新创建空的 diff 和 work 目录（Docker 会使用这些目录）
		if err := os.MkdirAll(upperDiffDir, 0755); err != nil {
			log.Warnf("Create diff dir failed: %v", err)
		}
		if err := os.MkdirAll(upperWorkDir, 0755); err != nil {
			log.Warnf("Create work dir failed: %v", err)
		}
	}

	// 如果已挂载，先卸载
	if _, err := os.Stat(mountPoint); err == nil {
		if isMounted, _ := isMountPoint(mountPoint); isMounted {
			if err := unmountUpperImage(mountPoint); err != nil {
				log.Warnf("Unmount failed: %v", err)
			}
		}
		// 删除挂载点目录
		os.RemoveAll(mountPoint)
	}

	// 分离 loop device
	if err := detachLoopDevice(imageFile); err != nil {
		log.Warnf("Detach loop device failed: %v", err)
	}

	// 删除文件
	if err := os.Remove(imageFile); err != nil {
		return fmt.Errorf("删除 upper 镜像文件失败: %v", err)
	}

	log.Infof("Remote disk limit succeed: %s", containerID)
	return nil
}

// UpdateContainerDiskLimit 更新容器的磁盘大小限制
func UpdateContainerDiskLimit(containerID string, newSizeMB float64) error {
	// 检查容器状态
	cli, err := docker.Client()
	if err != nil {
		return fmt.Errorf("获取 Docker 客户端失败: %v", err)
	}

	ctx := context.Background()
	info, err := cli.ContainerInspect(ctx, containerID)
	if err != nil {
		return fmt.Errorf("获取容器信息失败: %v", err)
	}

	// 检查容器是否处于关闭状态
	if info.State != nil && info.State.Running {
		return fmt.Errorf("容器正在运行中，无法修改磁盘大小限制")
	}

	// 调整 upper 镜像文件大小
	return resizeUpperImage(containerID, newSizeMB)
}

// getContainerUpperDir 获取容器的 overlayfs upper 层路径
func getContainerUpperDir(containerID string) (string, error) {
	cli, err := docker.Client()
	if err != nil {
		return "", fmt.Errorf("获取 Docker 客户端失败: %v", err)
	}

	ctx := context.Background()
	info, err := cli.ContainerInspect(ctx, containerID)
	if err != nil {
		return "", fmt.Errorf("获取容器信息失败: %v", err)
	}

	// 从 GraphDriver 中获取 UpperDir
	if info.GraphDriver.Data == nil {
		return "", fmt.Errorf("容器 GraphDriver 数据为空")
	}

	upperDir, ok := info.GraphDriver.Data["UpperDir"]
	if !ok || upperDir == "" {
		return "", fmt.Errorf("未找到容器的 UpperDir 属性")
	}

	return upperDir, nil
}
