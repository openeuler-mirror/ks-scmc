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
