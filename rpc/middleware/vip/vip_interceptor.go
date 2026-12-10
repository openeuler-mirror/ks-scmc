package vip

import (
	"context"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"scmc/common"
)

func isVIP(ip string) bool {
	vip := common.GetVIPAddr()
	if vip == "" { // 如果没有配置VIP， 单机模式放行
		return true
	}

	return (vip == ip)
}

// UnaryInterceptor 返回一元拦截器，验证请求是否通过 VIP 进入
func UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		serverIP := GetServerIP(ctx)
		if serverIP == "" {
			log.Warnf("Unable to obtain server IP, skipping validation, method=%s", info.FullMethod)
			return handler(ctx, req)
		}

		if !isVIP(serverIP) {
			log.Warnf("Non-VIP access attempt, serverIP=%s, method=%s", serverIP, info.FullMethod)
			return nil, status.Errorf(codes.PermissionDenied, "请通过VIP登录系统")
		}
		return handler(ctx, req)
	}
}

// StreamInterceptor 流式版本
func StreamInterceptor() grpc.StreamServerInterceptor {
	return func(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		serverIP := GetServerIP(ss.Context())
		if serverIP == "" {
			log.Warnf("Stream RPC: unable to obtain server IP, skipping validation, method=%s", info.FullMethod)
		} else if !isVIP(serverIP) {
			log.Warnf("Stream RPC: non-VIP access attempt, serverIP=%s, method=%s", serverIP, info.FullMethod)
			return status.Errorf(codes.PermissionDenied, "请通过VIP登录系统")
		}
		return handler(srv, ss)
	}
}
