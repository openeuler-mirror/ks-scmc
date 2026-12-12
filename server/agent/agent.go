package agent

import (
	"crypto/md5"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"scmc/common"
	"scmc/common/tasks"
	"scmc/model/kysec"
	"scmc/model/litedb"
	"scmc/rpc/middleware/debug"
	"scmc/rpc/pb/container"
	"scmc/rpc/pb/image"
	"scmc/rpc/pb/ipc"
	"scmc/rpc/pb/logging"
	"scmc/rpc/pb/network"
	"scmc/rpc/pb/node"
	"scmc/server/agent/internal"
	agenttasks "scmc/server/agent/tasks"
)

func getFileMD5(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", err
	}

	defer file.Close()

	hasher := md5.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func resumeNodeConfigs() {
	cfgs, err := litedb.NodeConfigList()
	if err != nil {
		log.Warnf("ContainerConfigList err=%v", err)
		return
	}

	for _, c := range cfgs {
		if c.SecurityConfig == nil {
			continue
		}
		if c.SecurityConfig.FileProtection != nil {
			fp := c.SecurityConfig.FileProtection
			if err := kysec.UpdateFileAccess(c.NodeID, fp.IsOn, fp.FileList, nil); err != nil {
				log.Warnf("UpdateFileAccess container=%v err=%v", c.NodeID, err)
			}
		}
		if c.SecurityConfig.ProcProtection != nil {
			pp := c.SecurityConfig.ProcProtection

			var hashes []string
			for _, rawPath := range pp.ExeList {

				fileHash, err := getFileMD5(rawPath)
				if err != nil {
					log.Warnf("获取文件哈希失败 path=%v err=%v", rawPath, err)
					continue
				}

				log.Debugf("添加白名单条目 path=%s hash=%s", rawPath, fileHash)
				hashes = append(hashes, fileHash)
			}

			if err := kysec.UpdateWhiteList("localhost", pp.IsOn, hashes, nil); err != nil {
				log.Warnf("UpdateWhiteList container=%v err=%v", "localhost", err)
			}
		}

		if c.SecurityConfig.NprocProtection != nil {
			IsOn := c.SecurityConfig.NprocProtection.IsOn

			defaultNetProList := common.GetNetworkProcWhitelist()
			// 合并用户列表和默认列表（保留顺序：用户列表在前，默认列表在后）
			mergedPaths := make([]string, 0, len(c.SecurityConfig.NprocProtection.ExeList)+len(defaultNetProList))
			mergedPaths = append(mergedPaths, c.SecurityConfig.NprocProtection.ExeList...)
			mergedPaths = append(mergedPaths, defaultNetProList...)

			// 去重逻辑（保留首次出现的元素）
			seen := make(map[string]struct{})
			uniquePaths := make([]string, 0, len(mergedPaths))
			for _, path := range mergedPaths {
				if _, exists := seen[path]; !exists {
					seen[path] = struct{}{}
					uniquePaths = append(uniquePaths, path)
				}
			}
			mergedPaths = uniquePaths
			ExeList := mergedPaths
			// 设置网络进程白名单
			if err := kysec.UpdateNprocProtection("localhost", IsOn, ExeList, []string{}); err != nil {
				log.Warnf("UpdateNprocProtection %v err: %v", "localhost", err)
			}
		}
	}
}

func resumeContainerConfigs() {
	cfgs, err := litedb.ContainerConfigList()
	if err != nil {
		log.Warnf("ContainerConfigList err=%v", err)
		return
	}

	for _, c := range cfgs {
		if c.SecurityConfig == nil {
			continue
		}

		kysec.CleanAll(c.ContainerID, true)
		if c.SecurityConfig.FileProtection != nil {
			fp := c.SecurityConfig.FileProtection
			if err := kysec.UpdateFileAccess(c.ContainerID, fp.IsOn, fp.FileList, nil); err != nil {
				log.Warnf("UpdateFileAccess container=%v err=%v", c.ContainerID, err)
			}
		}
		if c.SecurityConfig.ProcProtection != nil {
			// 与 setSecurityConfig 一致：用 ExeList + defaultShellPaths 的 hash 重配进程保护，避免 kysec.CleanAll 后白名单丢失
			if err := internal.ResumeContainerProcProtection(c.ContainerID, c.SecurityConfig.ProcProtection); err != nil {
				log.Warnf("ResumeContainerProcProtection container=%v err=%v", c.ContainerID, err)
			}
		}
		if c.SecurityConfig.NprocProtection != nil {
			pp := c.SecurityConfig.NprocProtection
			if err := kysec.UpdateNprocProtection(c.ContainerID, pp.IsOn, pp.ExeList, nil); err != nil {
				log.Warnf("UpdateNprocProtection container=%v err=%v", c.ContainerID, err)
			}
		}

		// 还原镜像签名携带的关键二进制 hash（NLMSG_FUNC_TYPE_PL）
		if len(c.SecurityConfig.ImageBinaryHashes) > 0 {
			entries := make([]kysec.ProcListEntry, 0, len(c.SecurityConfig.ImageBinaryHashes))
			for p, h := range c.SecurityConfig.ImageBinaryHashes {
				p = strings.TrimSpace(p)
				h = strings.TrimSpace(h)
				if p == "" || h == "" {
					continue
				}
				entries = append(entries, kysec.ProcListEntry{Path: p, HashHex: h})
			}
			if len(entries) > 0 {
				if err := kysec.UpdateProcList(c.ContainerID, true, entries, nil, true); err != nil {
					log.Warnf("UpdateProcList(container=%v) err=%v", c.ContainerID, err)
				}
			}
		}
	}
}

func updateVirtualNicMacAddr() {
	for i := 0; i < 5; i++ {
		internal.UpdataVirtualNicMAC()
		time.Sleep(time.Second * 30)
	}
}

func Server() (*grpc.Server, error) {
	opts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(debug.UnaryInterceptor()),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second, // If a client pings more than once every 10 seconds, terminate the connection
			PermitWithoutStream: true,             // Allow pings even when there are no active streams
		}),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle:     60 * time.Second, // If a client is idle for 60 seconds, send a GOAWAY
			MaxConnectionAge:      30 * time.Minute, // If any connection is alive for more than 30 minutes, send a GOAWAY
			MaxConnectionAgeGrace: 5 * time.Second,  // Allow 5 seconds for pending RPCs to complete before forcibly closing connections
			Time:                  20 * time.Second, // Ping the client if it is idle for 20 seconds to ensure the connection is still active
			Timeout:               5 * time.Second,  // Wait 5 second for the ping ack before assuming the connection is dead
		}),
	}

	s := grpc.NewServer(opts...)

	container.RegisterContainerServer(s, &internal.ContainerServer{})
	image.RegisterImageServer(s, &internal.ImageServer{})
	network.RegisterNetworkServer(s, &internal.NetworkServer{})
	node.RegisterNodeServer(s, &internal.NodeServer{})
	ipc.RegisterIpcBaseServer(s, &internal.IpcBaseServer{})
	logging.RegisterLoggingServer(s, &internal.LoggingServer{})

	// Restore disk limit mounts before resuming configs (fixes --restart=always after host reboot)
	internal.EnsureDiskLimitMountedForAll()
	// Restore extra data disk loop mounts (/var/lib/ks-scmc/extra-disks/<uuid>/*.img -> *.mnt) after host reboot
	internal.EnsureExtraDiskImagesMountedForAll()
	resumeContainerConfigs()
	resumeNodeConfigs()
	go internal.StartAllIpcContainer() // 自动启动IPC容器

	go updateVirtualNicMacAddr()

	go internal.NodeWhitelistConfig()
	go internal.ContainerWhiteConfig()
	go internal.CPUUsageProbe()
	go internal.NodeNetworkControlConfig()
	go internal.RuntimeLogWriter()
	go kysec.GetAuditLog()
	go kysec.FetchKernelLogs()

	// 注册后台任务
	tasks.AddTask(
		agenttasks.NewDiskResizeTask(),
		agenttasks.NewContainerDiskUsageInfluxTask(),
	)

	return s, nil
}
