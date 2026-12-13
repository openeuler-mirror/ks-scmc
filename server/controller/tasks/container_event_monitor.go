package tasks

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	pb "scmc/rpc/pb/logging"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
	log "github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/warnlog"
	"scmc/rpc/pb/logging"
	"scmc/server/controller/internal"
)

type ContainerEventMonitor struct {
	mu  sync.Map // 存储每个节点的监控状态
	cli *client.Client
}

var lastDieTime time.Time

func (c *ContainerEventMonitor) Interval() time.Duration {
	return time.Minute
}

func (c *ContainerEventMonitor) RunAtInit() bool {
	return true
}

func (c *ContainerEventMonitor) monitorContainerEvents(cli *client.Client, node *db.NodeInfo) {
