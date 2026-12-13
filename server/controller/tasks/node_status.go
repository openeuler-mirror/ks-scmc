package tasks

import (
	"context"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/warnlog"
	"scmc/rpc/pb/logging"
	pb "scmc/rpc/pb/node"
	"scmc/server/controller/internal"
)

type NodeStatus struct{}

func (n *NodeStatus) Interval() time.Duration {
	return time.Minute
}

func (n *NodeStatus) RunAtInit() bool {
	return true
}

func (n *NodeStatus) Run() {
	if common.IsMaster() {
		nodeData := getAllNodeData(true)
		for _, n := range nodeData {
			go writeNodeWatchLogs(n)
		}
	}
}

func getNodeUsage(n *db.NodeInfo) (*pb.NodeStatus, error) {
	conn, err := internal.GetAgentConn(n.Address)
	if err != nil {
		log.Warnf("Failed to connect to agent service, node=%+v", n)
		return nil, err
	}

	cli := pb.NewNodeClient(conn)
	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	now := time.Now()
	require := &pb.UsageRequest{
		StartTime: now.Add(-2 * time.Minute).Unix(),
		EndTime:   now.Unix(),
	}
	r, err := cli.Usage(ctx_, require)
	if err != nil {
		log.Warnf("get node Usage ID=%v address=%v: %v", n.ID, n.Address, err)
		s, ok := status.FromError(err)
		if ok && s.Code() == codes.Unavailable {
			return &pb.NodeStatus{
				State: int64(pb.NodeState_Offline),
			}, nil
		}
		return &pb.NodeStatus{
			State: int64(pb.NodeState_Unknown),
		}, nil
	}
	return r.Status, err
}

func getAllNodeData(needStatus bool) (r []*pb.NodeInfo) {
	nodes, err := db.ListNodes()
	if err != nil {
