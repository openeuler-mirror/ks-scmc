package vip

import (
	"context"
	"net"

	"google.golang.org/grpc/stats"
)

// contextKey 是私有类型，避免 key 冲突
type contextKey string

// LocalAddrKey 导出供外部使用（如拦截器），但一般不直接导出，而是通过函数访问
const localAddrKey = contextKey("vip-local-addr")

// StatsHandler 实现 stats.Handler，在连接建立时将本地地址注入 context
type StatsHandler struct{}

func (h *StatsHandler) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, localAddrKey, info.LocalAddr)
}

func (h *StatsHandler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	return ctx // 继承连接 context
}

func (h *StatsHandler) HandleConn(context.Context, stats.ConnStats) {}
func (h *StatsHandler) HandleRPC(context.Context, stats.RPCStats)   {}

// GetServerIP 从 context 中提取服务端 IP（供拦截器内部使用）
func GetServerIP(ctx context.Context) string {
	if localAddr, ok := ctx.Value(localAddrKey).(net.Addr); ok {
		if host, _, err := net.SplitHostPort(localAddr.String()); err == nil {
			return host
		}
	}
	return ""
}
