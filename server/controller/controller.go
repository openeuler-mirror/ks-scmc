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

