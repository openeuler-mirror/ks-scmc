package internal

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/session"
	"scmc/rpc"
	"scmc/rpc/middleware/auth"
	"scmc/rpc/pb/logging"
	pb "scmc/rpc/pb/user"
)

func generatePassword(input string) (string, error) {
	raw, err := bcrypt.GenerateFromPassword([]byte(input), bcrypt.DefaultCost)
	if err != nil {
		log.Warnf("bcrypt.GenerateFromPassword err=%v", err)
		return "", err
	}
	return string(raw), nil
}

type UserServer struct {
	pb.UnimplementedUserServer
}

// ExtractClientIP 从gRPC上下文(ctx)中提取客户端的IP地址
// 参数：ctx - gRPC请求上下文
// 返回值：客户端IP字符串（提取失败返回空字符串）
func (s *UserServer) ExtractClientIP(ctx context.Context) string {
	pr, ok := peer.FromContext(ctx)
	if !ok {
		return ""
	}

	addr := pr.Addr.String()
	if addr == "" {
		return ""
	}

	parts := strings.SplitN(addr, ":", 2)
	if len(parts) >= 1 {
		return parts[0]
	}

	return addr
}

func (s *UserServer) Login(ctx context.Context, in *pb.LoginRequest) (*pb.LoginReply, error) {
	// check inputs
	if len(in.Username) < 4 || len(in.Password) < 8 {
		return nil, rpc.ErrWrongPassword
	}

