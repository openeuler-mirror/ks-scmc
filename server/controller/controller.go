package controller

import (
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	"scmc/common"
	"scmc/common/tasks"
	"scmc/rpc/middleware/audit"
	"scmc/rpc/middleware/auth"
	"scmc/rpc/middleware/debug"
	"scmc/rpc/middleware/vip"
	"scmc/rpc/pb/container"
	"scmc/rpc/pb/image"
	"scmc/rpc/pb/ipc"
	"scmc/rpc/pb/logging"
	"scmc/rpc/pb/network"
	"scmc/rpc/pb/node"
	"scmc/rpc/pb/system"
	"scmc/rpc/pb/user"
	"scmc/server/controller/internal"
	coltasks "scmc/server/controller/tasks"
	"scmc/server/controller/thriftapi"
)

func Server() (*grpc.Server, error) {
	tlsCredentials, err := common.LoadTLSCredentials()
	if err != nil {
		return nil, fmt.Errorf("cannot load TLS credentials: %w", err)
	}

	s := grpc.NewServer(
		grpc.StatsHandler(&vip.StatsHandler{}),
		grpc.ChainUnaryInterceptor(vip.UnaryInterceptor(), debug.UnaryInterceptor(), auth.UnaryInterceptor(), audit.UnaryInterceptor()),
		grpc.ChainStreamInterceptor(vip.StreamInterceptor(), debug.StreamInterceptor(), auth.StreamInterceptor(), audit.StreamInterceptor()),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             20 * time.Second, // If a client pings more than once every 10 seconds, terminate the connection
			PermitWithoutStream: true,             // Allow pings even when there are no active streams
		}),
