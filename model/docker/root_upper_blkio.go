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
