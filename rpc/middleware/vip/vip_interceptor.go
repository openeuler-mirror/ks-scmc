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
