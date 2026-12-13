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
	if _, loaded := c.mu.LoadOrStore(node.Address, struct{}{}); loaded {
		log.Debugf("Node %s (%s) is already being monitored.", node.Name, node.Address)
		return
	}

	log.Debugf("Monitoring container events on node: %s (%s)", node.Name, node.Address)

	// 创建事件过滤器
	filter := filters.NewArgs(
		filters.Arg("type", events.ContainerEventType), // 仅监听容器事件
		filters.Arg("event", "die"),                    // 捕捉容器停止事件
		// filters.Arg("event", "restart"),               // 捕捉容器重启事件
		filters.Arg("event", "start"), // 捕捉容器重启事件
	)

	// 获取事件通道和错误通道
	eventChan, errChan := cli.Events(context.Background(), types.EventsOptions{
		Filters: filter,
	})

	// 处理事件流
	for {
		select {
		case event := <-eventChan:
			c.handleContainerEvent(event, node)
		case err := <-errChan:
			log.Warnf("Error receiving event: %v", err)
			c.mu.Delete((node.Address))
			return
			// case <-ctx.Done():
			// 	return
		}
	}
}

func (c *ContainerEventMonitor) handleContainerEvent(event events.Message, node *db.NodeInfo) {
	log.Debugf("ContainerEventMonitor handleContainerEvent event.Action:%s", event.Action)

	switch event.Action {
	case "die":
		// c.handleContainerDieEvent(event, node)
		exitCode, ok := event.Actor.Attributes["exitCode"]
		if !ok {
			log.Debugf("Exit code not found for container %.12s", event.Actor.ID)
			return
		}

		if exitCode == "0" {
			log.Debugf("Container %.12s died  normallyat %s code:%s ", event.Actor.ID, time.Unix(event.Time, 0), exitCode)
		} else {
			log.Debugf("Container %.12s died  abnormallyat %s code:%s ", event.Actor.ID, time.Unix(event.Time, 0), exitCode)
			// 容器异常退出，记录告警日志，前端（如 audadm 用户）可以看到
			c.handleContainerDieEvent(event, node, exitCode)
			lastDieTime = time.Unix(event.Time, 0)
		}
	// case "restart":
	// 	c.handleContainerRestartEvent(event, node)
	case "start":

		if !lastDieTime.IsZero() && time.Since(lastDieTime) < 5*time.Second {
			log.Debugf("Container %.12s auto-restarted at %s ", event.ID, time.Unix(event.Time, 0))

			c.handleContainerStartEvent(event, node)
		}
		lastDieTime = time.Time{}
	}
}

// 处理容器异常退出事件（退出码非 0）
func (c *ContainerEventMonitor) handleContainerDieEvent(event events.Message, node *db.NodeInfo, exitCode string) {
	log.Debugf("Container %s died abnormally on node %s (%s), exitCode=%s", event.Actor.ID, node.Name, node.Address, exitCode)

	// 优先使用容器名称标签；若不存在则回退到 ID 前 12 位
	containerName := event.Actor.Attributes["name"]
	if containerName == "" {
		containerName = fmt.Sprintf("%.12s", event.Actor.ID)
	}

	// 告警详情按需求展示为：“容器名称 容器异常离线”
	detail := fmt.Sprintf("%s 容器异常离线", containerName)

	// 创建告警日志：事件模块为容器，事件类型使用 STOP_CONTAINER 以便前端统一分类展示
	warnlog.Create([]*db.WarnLog{
		{
			NodeId:        node.ID,
			NodeInfo:      fmt.Sprintf("%s (%s)", node.Name, node.Address),
			EventType:     int64(logging.EVENT_TYPE_STOP_CONTAINER),
			EventModule:   int64(logging.EVENT_MODULE_CONTAINER),
			ContainerName: containerName,
			Detail:        detail,
		},
	})
}

/*
func (c *ContainerEventMonitor) handleContainerRestartEvent(event events.Message, node *db.NodeInfo) {
	log.Debugf("Container %s restarted on node %s (%s)", event.Actor.ID, node.Name, node.Address)

	// 创建告警日志
	warnlog.Create([]*db.WarnLog{
		{
			NodeId:        node.ID,
			NodeInfo:      fmt.Sprintf("%s (%s)", node.Name, node.Address),
			EventType:     int64(logging.EVENT_TYPE_RESTART_CONTAINER),
			EventModule:   int64(logging.EVENT_MODULE_CONTAINER),
			ContainerName: fmt.Sprintf("Container %.12s ", event.Actor.ID),
			Detail:        fmt.Sprintf("Container %s was restarted", event.Actor.ID),
		},
	})
}
// */

func (c *ContainerEventMonitor) handleContainerStartEvent(event events.Message, node *db.NodeInfo) {
	log.Debugf("Container %.12s started on node %s (%s)", event.Actor.ID, node.Name, node.Address)

	containerJSON, err := c.cli.ContainerInspect(context.Background(), event.Actor.ID)
	if err != nil {
		log.Errorf("Failed to get restart policy for container %s: %v", event.Actor.ID, err)
		return
	}

	containerName := strings.TrimPrefix(containerJSON.Name, "/")

	restartPolicy := containerJSON.HostConfig.RestartPolicy.Name
	maxRetryCount := containerJSON.HostConfig.RestartPolicy.MaximumRetryCount
	restartCount := containerJSON.RestartCount

	var detail string
	switch restartPolicy {
	case "on-failure":
		detail = fmt.Sprintf("容器 %s 异常退出重启（策略：%s，当前次数：%d，最大允许：%d）",
			containerName, restartPolicy, restartCount, maxRetryCount)
	case "always", "unless-stopped":
		detail = fmt.Sprintf("容器 %s 异常退出重启（策略：%s，当前次数：%d）",
			containerName, restartPolicy, restartCount)
	default:
		detail = fmt.Sprintf("容器 %s 手动启动（策略：%s）",
			containerName, restartPolicy)
	}

	if common.IsMaster() {
		// 创建告警日志
		warnlog.Create([]*db.WarnLog{
			{
				NodeId:        node.ID,
				NodeInfo:      fmt.Sprintf("%s (%s)", node.Name, node.Address),
				EventType:     int64(logging.EVENT_TYPE_START_CONTAINER),
				EventModule:   int64(logging.EVENT_MODULE_CONTAINER),
				ContainerName: fmt.Sprintf("容器 %s", containerName),
				Detail:        detail,
			},
		})
	} else {
		req := pb.WarnLog{
			NodeId:        node.ID,
			NodeInfo:      fmt.Sprintf("%s (%s)", node.Name, node.Address),
			EventType:     int64(logging.EVENT_TYPE_START_CONTAINER),
			EventModule:   int64(logging.EVENT_MODULE_CONTAINER),
			ContainerName: fmt.Sprintf("容器 %s", containerName),
			Detail:        detail,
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

func (c *ContainerEventMonitor) Run() {
	log.Debugf("ContainerEventMonitor Run start ")

	// 获取 Docker 客户端
	if c.cli == nil {
		cli, err := docker.Client()
		if err != nil {
			log.Errorf("Failed to create Docker client: %v", err)
			return
		}
		c.cli = cli
	}

	nodes, err := db.ListNodes()
	if err != nil {
		log.Errorf("Failed to list nodes: %v", err)
		return
	}

	localIPMap, err := getLocalIPs()
	if err != nil {
		log.Errorf("Failed to gt local IPs: %v", err)
		return
	}

	for _, node := range nodes {
		nodeIP := strings.TrimSpace(node.Address)
		if _, isLocal := localIPMap[nodeIP]; isLocal {
			go c.monitorContainerEvents(c.cli, node)
		}
	}
}
