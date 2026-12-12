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

