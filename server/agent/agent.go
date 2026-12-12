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
