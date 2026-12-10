package vip

import (
	"context"
	"net"

	"google.golang.org/grpc/stats"
)

// contextKey 是私有类型，避免 key 冲突
type contextKey string
