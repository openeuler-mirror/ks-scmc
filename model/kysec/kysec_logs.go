package kysec

import (
	"fmt"
	"net"
	"strings"

	log "github.com/sirupsen/logrus"

	"scmc/model/db"
	"scmc/model/litedb"
	"scmc/rpc/pb/logging"
)

/*
 * 获取本机所有IP
 */
func getAllIPs() ([]string, error) {
	var ips []string

	ifaces, err := net.Interfaces()
	if err != nil {
		log.Warnf("getAllIPs failed: %v", err)
		return nil, err
	}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue // 接口未激活
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}

		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}

			if ip == nil || ip.IsLoopback() {
				continue
			}

			ip = ip.To4()
			if ip == nil {
				continue // 不是IPv4地址
			}

			ips = append(ips, ip.String())
		}
	}

	if len(ips) == 0 {
		return nil, fmt.Errorf("getAllIPs failed, no valid ip")
	}
	return ips, nil
}

/*
 * 获取本机 nodeid
 */

func getNodeInfos() (int64, string, string, error) {
	ips, err := getAllIPs()
	if err != nil {
		return 0, "", "", err
	}
	nodes, err := db.ListNodes()
	if err != nil {
		return 0, "", "", err
	}

