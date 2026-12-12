package internal

import (
	// "bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"

	// "regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	log "github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/litedb"
	pb "scmc/rpc/pb/container"
)

const (
	containerSocketPath  = "/tmp/.X11-unix"
	containerAuthPath    = "/tmp/.xauth"
	authFile             = "Xauthority"
	containerNamePattern = `^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`
)

// 按环境变量键执行“存在则覆盖，不存在则追加”，用于避免同名变量重复
func upsertEnv(envs []string, key, value string) []string {
	if key == "" {
		return envs
	}
	prefix := key + "="
	item := prefix + value
	for i, e := range envs {
		if strings.HasPrefix(e, prefix) {
			envs[i] = item
			return envs
		}
	}
	return append(envs, item)
}

func containerGraphicSetup(containerName string, config *container.Config, hostConfig *container.HostConfig) error {
	hostPath := filepath.Join(common.Config.Agent.ContainerExtraDataBasedir, containerName)
	socketDir := filepath.Join(hostPath, "socket")
	if err := os.MkdirAll(socketDir, 0o755); err != nil {
		log.Warnf("mkdir %v: %v", socketDir, err)
		return err
	}

	authDir := filepath.Join(hostPath, "xauth")
