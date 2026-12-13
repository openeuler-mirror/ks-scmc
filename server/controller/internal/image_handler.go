package internal

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/common/tarsign"
	"scmc/model/db"
	"scmc/model/warnlog"
	"scmc/rpc"
	"scmc/rpc/middleware/auth"
	pb "scmc/rpc/pb/image"
	"scmc/rpc/pb/logging"
	"scmc/server/args"
)

type ImageUploadStream struct {
	ss pb.Image_UploadServer
}

func (s ImageUploadStream) Read() ([]byte, error) {
	r, err := s.ss.Recv()
	if err != nil {
		return nil, err
	}

	return r.ChunkData, nil
}

func (s ImageUploadStream) Context() context.Context {
	return s.ss.Context()
}

type ImageUpdateStream struct {
	ss pb.Image_UpdateServer
}

func (s ImageUpdateStream) Read() ([]byte, error) {
	r, err := s.ss.Recv()
	if err != nil {
		return nil, err
	}

	return r.ChunkData, nil
}

func (s ImageUpdateStream) Context() context.Context {
	return s.ss.Context()
}

type ImageServer struct {
	pb.UnimplementedImageServer
}

func (s *ImageServer) noticeAgentSync(removes []string, newImg *db.ImageInfo) {
	nodes, err := db.ListNodes()
	if err != nil {
		log.Errorf("db.ListNodes err=%v", err)
		return
	}

	loads := []*pb.LoadInfo{}
	if newImg != nil {
		loads = append(loads, &pb.LoadInfo{
			ImageId: newImg.ImageId,
			Path:    newImg.FilePath,
			Tag:     newImg.Name + ":" + newImg.Version,
		})
	}

	// 遍历各节点通过ImagePull拉取镜像
	for _, n := range nodes {
		conn, err := GetAgentConn(n.Address)
		if err != nil {
			continue
		}

		req := pb.AgentSyncRequest{
			ToRemove: removes,
			ToLoad:   loads,
		}

		req.Uuid = n.UUID
		if _, err = pb.NewImageClient(conn).AgentSync(context.Background(), &req); err != nil {
			log.Warnf("AgentSync req=%+v node=%+v err=%v", &req, n, err)
		} else {
			log.Debugf("AgentSync req=%+v node=%+v OK", &req, n)
		}
	}
}

func (s *ImageServer) noticeNewImage(i *db.ImageInfo) {
	if i.VerifyStatus == db.VerifyPass && i.ApprovalStatus == db.ApprovalPass {
		go func() {
			s.noticeAgentSync(nil, i)
		}()
	}
}

