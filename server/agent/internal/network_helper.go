package internal

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/model/docker"
	"scmc/model/iptables"
	"scmc/model/litedb"
	pb "scmc/rpc/pb/container"
)

func ipv4ToUint(ipaddr net.IP) uint32 {
	if ipaddr.To4() == nil {
		return 0
	}
	return binary.BigEndian.Uint32(ipaddr.To4())
}

func ipStrToUint(ipaddr string) uint32 {
	ip := net.ParseIP(ipaddr)
	if ip == nil {
		return 0
	}

	return ipv4ToUint(ip)
}

func uintToIPv4(ipaddr uint32) net.IP {
	ip := make(net.IP, net.IPv4len)

	// Proceed conversion
	binary.BigEndian.PutUint32(ip, ipaddr)

	return ip
}

func isPredefinedNetwork(name string) bool {
	return name == "bridge" || name == "host" || name == "none"
}

