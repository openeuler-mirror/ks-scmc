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

func getContainerIPs(skipContainerID, matchIface string) (map[uint32]bool, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, err
	}

	opts := types.ContainerListOptions{All: true, Size: true}
	containers, err := cli.ContainerList(context.Background(), opts)
	if err != nil {
		log.Warnf("ContainerList: %v", err)
		return nil, err
	}

	containerIPs := make(map[uint32]bool)
	for _, c := range containers {
		if skipContainerID == c.ID {
			continue // (self) container id to skip
		}

		for k, n := range c.NetworkSettings.Networks {
			if k != matchIface {
				continue
			}

			var ipStr string
			if n.IPAMConfig != nil && n.IPAMConfig.IPv4Address != "" {
				ipStr = n.IPAMConfig.IPv4Address
			} else if n.IPAddress != "" {
				ipStr = n.IPAddress
			}
			containerIPs[ipStrToUint(ipStr)] = true
		}
	}
	return containerIPs, nil
}

func checkIPConflict(iface types.NetworkResource, containerId string, ipAddr *string, masklen int) bool {
	if iface.IPAM.Config == nil || len(iface.IPAM.Config) < 1 {
		return false
	}

	containerIPs, err := getContainerIPs(containerId, iface.Name)
	if err != nil {
		return false
	}

	_, subnet, _ := net.ParseCIDR(iface.IPAM.Config[0].Subnet)
	if *ipAddr != "" { // 处理用户输入的IP
		if masklen == 0 {
			masklen, _ = subnet.Mask.Size()
		}
		ipNet, _, _ := net.ParseCIDR(fmt.Sprintf("%s/%d", *ipAddr, masklen))
		if !subnet.Contains(ipNet) {
			log.Warnf("ipnet=%v not int subnet=%v", ipNet, subnet)
			return false // ip不在子网段内
		}

		// 判断IP是否已使用
		ip := ipStrToUint(*ipAddr)
		if _, ok := containerIPs[ip]; ok {
			log.Warnf("ip=%v is used by other container", *ipAddr)
			return false // ip已被其他容器使用
		}
		return true
	}

	// 没有输入IP，分配IP
	for i := ipv4ToUint(subnet.IP) + uint32(2); ; i++ {
		if _, ok := containerIPs[i]; ok {
			continue
		}

		ip := uintToIPv4(i)
		if !subnet.Contains(ip) {
			break
		}
		*ipAddr = ip.String()
		return true
	}

	log.Warnf("subnet=%v has no free ips", subnet)
	return false
}

func checkNetworkInfo(ifaceName, containerId string, ipAddr *string, masklen int) error {
	cli, err := docker.Client()
