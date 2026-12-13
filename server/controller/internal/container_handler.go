package internal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"scmc/model/db"
	"scmc/rpc"
	"scmc/rpc/middleware/auth"
	pb "scmc/rpc/pb/container"
	"scmc/server/args"
)

type ExportBackupStream struct {
	ss pb.Container_ExportBackupClient
}

func (s ExportBackupStream) Read() ([]byte, error) {
	r, err := s.ss.Recv()
	if err != nil {
		return nil, err
	}

	return r.Data, nil
}

func (s ExportBackupStream) Context() context.Context {
	return s.ss.Context()
}

type ContainerServer struct {
	pb.UnimplementedContainerServer
}

func (s *ContainerServer) List(ctx context.Context, in *pb.ListRequest) (*pb.ListReply, error) {
	nodes, err := db.ListNodes()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	nodeIDs := in.NodeIds
	if len(nodeIDs) == 0 {
		for _, n := range nodes {
			nodeIDs = append(nodeIDs, n.ID)
		}
	}

	var (
		mtx     sync.Mutex
		wg      sync.WaitGroup
		reply   pb.ListReply
		counter = countInt64(nodeIDs)
	)

	for _, n := range nodes {
		if counter[n.ID] == 0 {
			continue
		}

		wg.Add(1)
		go func(n *db.NodeInfo) {
			defer wg.Done()
			conn, err := getAgentConn(n.Address)
			if err != nil {
				mtx.Lock()
				defer mtx.Unlock()
				reply.FailNodes = append(reply.FailNodes, n.Address)
				return
			}

			r, err := pb.NewContainerClient(conn).List(ctx, in)
			if err != nil {
				log.Warnf("container.List node=%+v, err=%v", n, err)
				mtx.Lock()
				defer mtx.Unlock()
				reply.FailNodes = append(reply.FailNodes, n.Address)
				return
			}

			for i := range r.Containers {
				r.Containers[i].NodeId = n.ID
				r.Containers[i].NodeAddress = n.Address
			}
			mtx.Lock()
			defer mtx.Unlock()
			reply.Containers = append(reply.Containers, r.Containers...)
		}(n)
	}

	wg.Wait()
	sort.Slice(reply.Containers, func(i, j int) bool {
		c0 := reply.Containers[i]
		c1 := reply.Containers[j]
		if c0.NodeId != c1.NodeId {
			return c0.NodeId < c1.NodeId
		}

		var n0, n1 string
		if c0.Info != nil {
			n0 = c0.Info.Name
		}
		if c1.Info != nil {
			n1 = c1.Info.Name
		}
		return strings.Compare(n0, n1) < 0
	})
	return &reply, nil
}

func (s *ContainerServer) Create(ctx context.Context, in *pb.CreateRequest) (*pb.CreateReply, error) {
	if in.Configs == nil || in.NodeId <= 0 {
		return nil, rpc.ErrInvalidArgument
	} else if !args.ContainerName.Check(in.Configs.Name) {
		return nil, status.Errorf(codes.InvalidArgument, "容器名参数错误")
	} else if !args.ContainerDesc.Check(in.Configs.Desc) {
		return nil, status.Errorf(codes.InvalidArgument, "容器描述参数错误")
	}
	if in.Configs.ResourceLimit != nil {
		r := in.Configs.ResourceLimit
		if !args.Float64Resource.Check(r.CpuLimit, r.DiskLimit, r.MemoryLimit, r.MemorySoftLimit) ||
			!args.Int64Resource.Check(r.CpuPrio) {
			return nil, rpc.ErrContainerResourceArgs
		}
	}

	n, err := db.QueryNodeByID(in.NodeId)
	if err != nil {
		if err == db.ErrRecordNotFound {
			return nil, rpc.ErrNotFound
		}
		return nil, rpc.ErrDatabaseFail
	}

	if err := CheckImageLegal(in.NodeId, in.Configs.Image); err != nil {
		return nil, err
	}

	// 若镜像验签元数据包含 BinaryHashes（已在镜像上传时落库），则在创建容器时下发给 agent
	images, err := db.GetImageMap()
	if err == nil {
		if img := images[in.Configs.Image]; img != nil && strings.TrimSpace(img.BinaryHashes) != "" {
			var m map[string]string
			if e := json.Unmarshal([]byte(img.BinaryHashes), &m); e == nil && len(m) > 0 {
				if in.Configs.SecurityConfig == nil {
					in.Configs.SecurityConfig = &pb.SecurityConfig{}
				}
				if in.Configs.SecurityConfig.ImageBinaryHashes == nil {
					in.Configs.SecurityConfig.ImageBinaryHashes = make(map[string]string, len(m))
				}
				for k, v := range m {
					in.Configs.SecurityConfig.ImageBinaryHashes[k] = v
