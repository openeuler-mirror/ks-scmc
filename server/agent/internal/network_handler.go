package internal

import (
	"bufio"
	"context"
	"fmt"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	log "github.com/sirupsen/logrus"
	"github.com/vishvananda/netlink"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/common/aes"
	"scmc/model/docker"
	"scmc/model/iptables"
	"scmc/rpc"
	pb "scmc/rpc/pb/network"
)

const (
	defaultContainerChain = "INPUT"
	defaultNodeChain      = "OUTPUT"
	defaultPolicy         = "ACCEPT"
)

const VirtualNicBase = "/sys/devices/virtual/net"

type NetworkServer struct {
	pb.UnimplementedNetworkServer
}

func parseSubnet(s string) (string, int, error) {
	if len(s) == 0 {
		return "", 0, nil
	}

	ip, info, err := net.ParseCIDR(s)
	if err != nil {
		return "", 0, err
	}

	n, _ := info.Mask.Size()
	return ip.String(), int(n), nil
}

func isVirtualNic(name string) (bool, error) {
	_, err := os.Stat(filepath.Join(VirtualNicBase, name))
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		log.Warnf("os.Stat(%v/%v) err=%v", VirtualNicBase, name, err)
		return false, err
	}
	return true, nil
}

func (s *NetworkServer) listDockerIfaces(ctx context.Context) ([]*pb.NetworkInterface, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	ns, err := cli.NetworkList(ctx, types.NetworkListOptions{})
	if err != nil {
		log.Warnf("NetworkList: %v", err)
