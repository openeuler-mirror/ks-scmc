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
