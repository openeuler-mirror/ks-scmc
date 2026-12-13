package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/litedb"
	"scmc/model/warnlog"
	"scmc/rpc/pb/container"
	"scmc/rpc/pb/logging"
	"scmc/server/controller/internal"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/client"
	log "github.com/sirupsen/logrus"
	pb "scmc/rpc/pb/logging"
)

// BlkioHistory 存储容器上一次Blkio统计数据，用于计算速率（字节数+时间戳）
type BlkioHistory struct {
	LastReadBytes  uint64    // 上一次读字节总数
	LastWriteBytes uint64    // 上一次写字节总数
	LastTime       time.Time // 上一次统计时间
}
