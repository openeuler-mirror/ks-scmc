//go:build !linux
// +build !linux

package docker

// 非 Linux 环境下返回空（用于本地静态检查/编辑）。
func BlkioDeviceKeyForUpperImageLoop(containerID string) (string, error) {
	return "", nil
}

