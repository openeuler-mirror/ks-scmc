/*
 * 不是通过安全容器客户端创建的容器也是非法的
 * 见: 116507
// */

package tasks

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/litedb"
	"scmc/model/warnlog"
	"scmc/rpc/pb/logging"
	"scmc/server/controller/internal"

	"github.com/docker/docker/api/types"
	log "github.com/sirupsen/logrus"
	pb "scmc/rpc/pb/logging"
)

var checkSyncGuard sync.Mutex

type IllegalContainerExt struct{}

func (i *IllegalContainerExt) Interval() time.Duration {
	return time.Second
}

func (i *IllegalContainerExt) RunAtInit() bool {
	return true
}

func (i *IllegalContainerExt) isIpcContainer(id string) bool {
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

func (i *IllegalContainerExt) isContainerCreateByShell(id string) bool {
	_, err := litedb.GetContainerConfig(id)
	if err != nil {
		return true
	}
	return false
}

func (i *IllegalContainerExt) containerName(names []string) string {
	// 参考docker cli实现 去掉link特性连接的其他容器名
	for _, name := range names {
		if strings.HasPrefix(name, "/") && len(strings.Split(name[1:], "/")) == 1 {
			return name[1:]
		}
	}
	return ""
}

func (i *IllegalContainerExt) WriteWarnLog(node *db.NodeInfo, cntName string) {
	if common.IsMaster() {
		warnlog.Create([]*db.WarnLog{
			{
				NodeId:        node.ID,
				NodeInfo:      fmt.Sprintf("%s（%s）", node.Name, node.Address),
				EventType:     int64(logging.EVENT_TYPE_WARN_ILLEGAL_CONTAINER),
				EventModule:   int64(logging.EVENT_MODULE_CONTAINER),
				ContainerName: cntName,
				Detail:        "容器镜像非法",
			},
		})
	} else { // 如该是备机，转发到主数据库
		req := pb.WarnLog{
			NodeId:        node.ID,
			NodeInfo:      fmt.Sprintf("%s（%s）", node.Name, node.Address),
			EventType:     int64(logging.EVENT_TYPE_WARN_ILLEGAL_CONTAINER),
			EventModule:   int64(logging.EVENT_MODULE_CONTAINER),
			ContainerName: cntName,
			Detail:        "容器镜像非法",
		}

		// 获取 VIP 地址
		vip := common.GetVIPAddr()
		if vip != "" {
			conn, err := internal.GetAgentConn(vip)
			if err == nil {
				go func() {
					cli := pb.NewLoggingClient(conn)
					ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
					defer cancel()
					_, err := cli.ContainerWarnEvent(ctx, &req)
					if err != nil {
						log.Warnf("ContainerWarnEvent error: %v", err)
					}
				}()
			} else {
				log.Warnf("Failed to get agent conn for VIP %s:%v", vip, err)
			}
		} else {
			log.Warnf("Failed to forward warn log: VIP address is empty!")
		}
	}
}

func (i *IllegalContainerExt) checkContainers(node *db.NodeInfo) {
	cli, err := docker.Client()
	if err != nil {
		log.Warnf("docker Client err: %v", err)
		return
	}

	opts := types.ContainerListOptions{All: false, Size: true}
	containers, err := cli.ContainerList(context.Background(), opts)
	if err != nil {
		log.Warnf("ContainerList err: %v", err)
		return
	}

	for _, c := range containers {
		if i.isIpcContainer(c.ID) { // ipc 容器
			continue
		}

		if i.isContainerCreateByShell(c.ID) { // 没有在数据库里面
			name := i.containerName(c.Names)
			i.WriteWarnLog(node, name)
			go func(id string) {
				timeout := time.Second
				cli.ContainerStop(context.Background(), id, &timeout)
			}(c.ID)
		}
	}
}

func (i *IllegalContainerExt) Run() {
	nodes, err := db.ListNodes()
	if err != nil {
		log.Errorf("db.ListNodes err=%v", err)
		return
	}

	localIPMap, err := getLocalIPs()
	if err != nil {
		log.Errorf("Failed to get local IPs: %v", err)
		return
	}

	var localNode *db.NodeInfo
	for _, node := range nodes {
		nodeIP := strings.TrimSpace(node.Address)
		if _, isLocal := localIPMap[nodeIP]; isLocal {
			localNode = node
			break
		}
	}

	if localNode == nil {
		return
	}

	checkSyncGuard.Lock()
	defer checkSyncGuard.Unlock()
	i.checkContainers(localNode)
}
