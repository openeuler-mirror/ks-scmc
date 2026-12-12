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
		return nil, transDockerError(err)
	}

	ifaces := make([]*pb.NetworkInterface, 0, len(ns))
	for _, n := range ns {
		// 不显示默认网卡
		if isPredefinedNetwork(n.Name) {
			continue
		}
		if len(n.IPAM.Config) != 1 {
			log.Warnf("bridge network[%s] unexpect config %v", n.Name, n.IPAM.Config)
			continue
		}

		conf := n.IPAM.Config[0]
		addr, masklen, err := parseSubnet(conf.Subnet)
		if err != nil {
			log.Warnf("bridge network[%s] parse subnet=%v return err=%v", n.Name, conf.Subnet, err)
		}

		detail, err := cli.NetworkInspect(ctx, n.Name, types.NetworkInspectOptions{})
		if err != nil {
			log.Warnf("NetworkInspect: %v", err)
		}

		var linkIfs string
		if detail.Options != nil {
			linkIfs = detail.Options["parent"]
		}

		ifaces = append(ifaces, &pb.NetworkInterface{
			Name:      n.Name,
			BindReal:  linkIfs,
			IpAddress: addr,
			IpMaskLen: int32(masklen),
			Gateway:   conf.Gateway,
			IsUp:      true,
		})
	}
