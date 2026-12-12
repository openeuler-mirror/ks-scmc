package internal

import (
	"context"

	log "github.com/sirupsen/logrus"

	"scmc/model/db"
	"scmc/model/warnlog"
	pb "scmc/rpc/pb/logging"
)

type LoggingServer struct {
	pb.UnimplementedLoggingServer
}

func (s *LoggingServer) ContainerWarnEvent(ctx context.Context, in *pb.WarnLog) (*pb.WarnLogReply, error) {
	var reply pb.WarnLogReply
	if in != nil {
		warnlog.Create([]*db.WarnLog{
			{
				NodeId:        in.NodeId,
				NodeInfo:      in.NodeInfo,
				EventType:     in.EventType,
				EventModule:   in.EventModule,
				ContainerName: in.ContainerName,
				Detail:        in.Detail,
			},
		})
	}
	log.Warnf("ContainerWarnEvent in: %v", in)
	return &reply, nil
}
