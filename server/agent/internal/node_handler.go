package internal

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/shirou/gopsutil/disk"
	"github.com/shirou/gopsutil/mem"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/iptables"
	"scmc/model/kysec"
	"scmc/model/litedb"
	"scmc/model/opensnitch"
	"scmc/rpc"
	pb "scmc/rpc/pb/node"
	"scmc/rpc/pb/security"
)

const gigaBytes = 1 << 30

type NodeServer struct {
	pb.UnimplementedNodeServer
}

// 默认端口
var blockedPorts = map[uint32]bool{
	3306:  true, // mysql
	8080:  true, // cadvisor
	8086:  true, // influxdb
	19091: true,
	10051: true, // agent
	10050: true, // controller
	873:   true, // rsyncd
	33060: true, // mysql
	8088:  true, // influxdb
}

func detectNodeSSHPort() int32 {
	out, err := exec.Command("sshd", "-T").CombinedOutput()
	if err != nil {
		log.Warnf("Detect SSHD Port Failed: %v", err)
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "port ") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "port "))
		port, convErr := strconv.Atoi(value)
		if convErr != nil || port <= 0 || port > 65535 {
			log.Warnf("Parse SSHD Port Failed: %v", value)
			return 0
		}
		return int32(port)
	}
	return 0
}

func isIpcContainer(id string) bool {
	cfg, err := litedb.GetIpcConfigByID(id)
	if err != nil {
		return false
	}

	// 记录不存在的时候 cfg 和 err 都为 nil
	if cfg == nil {
		return false
	}

	return true
}

// 容器记录不再数据库中不展示
func isContainerCreateByShell(id string) bool {
	_, err := litedb.GetContainerConfig(id)
	if err != nil { // 不存在数据库记录，说明非我们客户端创建
		return true
