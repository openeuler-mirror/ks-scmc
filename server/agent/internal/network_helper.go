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
	if err != nil {
		return err
	}

	// 检查网卡是否存在
	if isPredefinedNetwork(ifaceName) {
		log.Errorf("Unsupported interface=%v", ifaceName)
		return status.Error(codes.Internal, "网卡未找到")
	}

	iface, err := cli.NetworkInspect(context.Background(), ifaceName, types.NetworkInspectOptions{})
	if err != nil {
		log.Errorf("NetworkInspect networkID=%v err=%v", iface, err)
		return status.Error(codes.Internal, "网卡未找到")
	}

	if *ipAddr == "" && iface.Driver == "bridge" {
		// bridge 网卡通过docker自动分配IP
		return nil
	}

	if !checkIPConflict(iface, containerId, ipAddr, masklen) {
		return status.Error(codes.InvalidArgument, "IP冲突")
	}

	return nil
}

// 设置磁盘限速
func setdisklimit(containerId string) {
	outCfg, err := litedb.GetContainerOutConfig(containerId)
	if err != nil {
		return
	}

	rStr := fmt.Sprintf("%d", outCfg.Config.DiskRbw)
	docker.SetContainerDiskLimit("disk_rbw", containerId, rStr)

	wStr := fmt.Sprintf("%d", outCfg.Config.DiskWbw)
	docker.SetContainerDiskLimit("disk_wbw", containerId, wStr)

	cfg, err := litedb.GetContainerConfig(containerId)
	if err == nil && cfg != nil && len(outCfg.Config.Disks) > 0 {
		disks := fromOutDiskConfigs(outCfg.Config.Disks)
		if err := applyExtraDiskBlkioLimits(containerId, cfg.UUID, disks, nil); err != nil {
			log.Warnf("applyExtraDiskBlkioLimits on start container=%s err=%v", containerId, err)
		}
	}
}

// 容器启动，启动容器内配置的相关应用
func runAppEntry(containerId string) {
	outCfg, err := litedb.GetContainerOutConfig(containerId)
	if err != nil {
		return
	}

	if !outCfg.Config.AppRun {
		return
	}

	allApp, err := litedb.ListAppEntry(containerId)
	if err != nil || len(allApp) == 0 {
		return
	}

	cli, err := docker.Client()
	if err != nil {
		return
	}

	if !containerIsRunning(context.Background(), cli, containerId) {
		return
	}

	for _, app := range allApp {
		if app.IsGUI {
			continue
		}

		if appIsRunningWithCli(context.Background(), cli, app.IDResponse) {
			continue
		}

		idRes, err := cli.ContainerExecCreate(context.Background(), containerId, types.ExecConfig{
			Cmd: strings.Split(app.ExePath, " "),
		})

		if err != nil || idRes.ID == "" {
			continue
		}

		if err := cli.ContainerExecStart(context.Background(), idRes.ID, types.ExecStartCheck{
			Detach: true,
			Tty:    false,
		}); err != nil {
			log.Warnf("err = %v", err)
			continue
		}

		app.IDResponse = idRes.ID
		if err := litedb.UpdateAppEntry(app); err != nil {
			log.Warnf("err = %v", err)
			continue
		}
	}
}

// 容器网卡限速
func setnetworklimit(containerID string) {
	cli, err := docker.Client()
	if err != nil {
		return
	}
	info, _, err := cli.ContainerInspectWithRaw(context.Background(), containerID, true)
	if err != nil {
		return
	}
	if info.NetworkSettings == nil {
		return
	}
	s := &ContainerServer{}
	for iface := range info.NetworkSettings.Networks {
		if isPredefinedNetwork(iface) {
			continue
		}
		s.ContainerTCConfig(containerID, iface)
	}
}

func runGui(id string) {
	s := &ContainerServer{}
	cfg, err := litedb.GetContainerConfig(id)
	if err == nil {
		s.ExecSSHAccessContainerGUI(id, cfg.ContainerName, "/do.sh")
	}
}

func ContainerWhiteConfig() error {
	eventProcessor := func(cli *client.Client, e events.Message) {
		switch e.Status {
		case "start":
			{
				info, err := cli.ContainerInspect(context.Background(), e.ID)
				if err != nil || info.State.Pid == 0 {
					log.Warnf("%v call ContainerInspect err(%v) or container not start", e.ID, err)
				} else {
					if common.IsMaster() { // 主设备，同步启动 app
						go runAppEntry(e.ID)
					}
					go setdisklimit(e.ID)
					go setnetworklimit(e.ID)
					go runGui(e.ID)
					var name string
					if e.Actor.Attributes != nil {
						name = e.Actor.Attributes["name"]
					}
					log.Infof("%v-%v: pid(%v)", e.ID, name, info.State.Pid)
					fileName := e.ID + "-" + name
					if os.Stat(fileName); os.IsNotExist(err) {
						iptables.ContainerWhitelistInitialization(fileName, info.State.Pid)
					} else {
						// fileName = "/var/lib/ks-scmc/networks/iptables/" + fileName
						fileName = filepath.Join(common.Config.Network.IPtablesPath, fileName)
						go func(pid int, fPath string) {
							log.Infof("Scheduling delayed iptables update for PID %d", pid)
							time.Sleep(10 * time.Second)
							maxRetries := 3
							for i := 0; i < maxRetries; i++ {
								err := iptables.UpdateContainerIPtablesFromFile(fPath, pid)
								if err == nil {
									log.Infof("Successfully updated iptables for PID %d", pid)
									return
								}

								if i < maxRetries-1 {
									log.Warnf("Attempt %d/%d failed for PID %d: %v. Retrying in 5s...",
										i+1, maxRetries, pid, err)
									time.Sleep(5 * time.Second)
								}
							}
							log.Errorf("Failed to update iptables for PID %d after %d attempts", pid, maxRetries)
						}(info.State.Pid, fileName)
					}
				}
			}
		}
	}

	// 单条 Events() 流上持续读取；仅在流结束或出错时重新订阅。
	// 禁止在每条事件后再次调用 Events()，否则会泄漏 /events 连接与 FD（too many open files）。
reconnect:
	for {
		cli, err := docker.Client()
		if err != nil {
			return err
		}

		options := types.EventsOptions{}
		eventq, errq := cli.Events(context.Background(), options)

		for {
			select {
			case evt := <-eventq:
				eventProcessor(cli, evt)
			case err, ok := <-errq:
				if ok && err != nil {
					log.Infof("error getting events from daemon: %v", err)
				}
				time.Sleep(time.Second)
				continue reconnect
			}
		}
	}
}

func getLinkIfs() []string {
	var linkIfs []string
	cli, err := docker.Client()
	if err != nil {
		return linkIfs
	}

	list, err := cli.NetworkList(context.Background(), types.NetworkListOptions{})
	if err != nil {
		log.Warnf("NetworkList: %v", err)
		return linkIfs
	}

	for _, i := range list {
		// 因网络访问控制权限是影响指定网卡的对应网段，未防止主机不能通外网，因此只处理桥接网络，不处理macvlan网络
		if i.Driver != "bridge" {
			continue
		}

		// 默认网卡
		if isPredefinedNetwork(i.Name) {
			continue
		}

		if len(i.IPAM.Config) != 1 {
			log.Warnf("bridge network[%s] unexpect config %v", i.Name, i.IPAM.Config)
			continue
		}

		inspect, err := cli.NetworkInspect(context.Background(), i.Name, types.NetworkInspectOptions{})
		if err != nil {
			log.Warnf("NetworkInspect: %v", err)
		}

		if inspect.Options == nil {
			continue
		}

		ifs := inspect.Options["com.docker.network.bridge.name"]
		if ifs == "" {
			continue
		}

		linkIfs = append(linkIfs, ifs)
	}

	return linkIfs
}

func NodeWhitelistConfig() error {
	IPtablesPath := common.Config.Network.IPtablesPath
	_, err := os.Stat(IPtablesPath)
	if err != nil {
		if os.IsNotExist(err) {
			err := os.MkdirAll(IPtablesPath, 0o666)
			if err != nil {
				log.Warnf("mkdir %v err: %v", IPtablesPath, err)
			}
		}
	}

	linkifs := getLinkIfs()
	for _, ifs := range linkifs {
		iptables.NodeWhitelistInit(ifs)
	}

	return nil
}

func NodeNetworkControlConfig() error {
	time.Sleep(30 * time.Second)
	IPtablesPath := common.Config.Network.IPtablesPath
	_, err := os.Stat(IPtablesPath)
	if err != nil {
		if os.IsNotExist(err) {
			err := os.MkdirAll(IPtablesPath, 0o666)
			if err != nil {
				log.Warnf("mkdir %v err: %v", IPtablesPath, err)
			}
		}
	}
	err = iptables.NodeControlInit()
	if err != nil {
		return err
	}
	return nil
}

func dockerNetworkDisconnect(ctx context.Context, cli *client.Client, containerID, iface string) error {
	err := cli.NetworkDisconnect(ctx, iface, containerID, true)
	if err != nil {
		log.Warnf("NetworkDisconnect: %v", err)
	}
	return err
}

func dockerNetworkConnect(ctx context.Context, cli *client.Client, containerID string, n *pb.NetworkConfig) error {
	config := &network.EndpointSettings{
		NetworkID:   n.Interface,
		Gateway:     n.Gateway,
		IPAddress:   n.IpAddress,
		IPPrefixLen: int(n.IpPrefixLen),
		MacAddress:  n.MacAddress,
		IPAMConfig: &network.EndpointIPAMConfig{
			IPv4Address: n.IpAddress,
		},
	}

	err := cli.NetworkConnect(ctx, n.Interface, containerID, config)
	if err != nil {
		log.Warnf("NetworkConnect: %v", err)
		return transDockerError(err)
	}
	return nil
}

// 通过网卡名称，返回网卡对应的mac地址
func getNicMac(nicName string) (string, error) {
	if strings.TrimSpace(nicName) == "" {
		return "", fmt.Errorf("Unsupported interface %v", nicName)
	}

	intf, err := net.InterfaceByName(nicName)
	if err != nil {
		return "", fmt.Errorf("Unsupported interface %v, err %v", nicName, err)
	}
	mac := intf.HardwareAddr
	if mac == nil {
		return "", fmt.Errorf("Unsupported interface %v, mac is nil", nicName)
	}

	return mac.String(), nil
}

// 通过网卡名称，返回网卡对应的配置文件路径
func getNicFileName(nicName string) (string, error) {
	ifcfgPath := "/etc/sysconfig/network-script/" + "ifcfg-" + nicName
	if nicFileExists(ifcfgPath) {
		return ifcfgPath, nil
	}

	mac, err := getNicMac(nicName)
	if err != nil {
		log.Warnf("Get %s Mac Address err: %v", nicName, err)
		mac = ""
	}

	// 网卡名称与配置文件名称不匹配
	links, err := getAllifcfgFile()
	if err != nil {
		return ifcfgPath, err
	}

	for _, filePath := range links {
		config, err := ParseIfcfg(filePath)
		if err != nil {
			continue
		}

		if checkNicInMap(config, nicName, mac) {
			return filePath, nil
		}
	}

	return ifcfgPath, fmt.Errorf("Unsupported interface %v", nicName)
}

// 判断文件是否存在
func nicFileExists(path string) bool {
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	return false
}

// 遍历目录返回文件路径
func getAllifcfgFile() ([]string, error) {
	sysPath := filepath.Join("/etc/sysconfig/network-scripts", "ifcfg-*")
	links, err := filepath.Glob(sysPath)
	if err != nil {
		return nil, err
	}
	return links, nil
}

// 读取网卡的配置文件
func ParseIfcfg(fileName string) (map[string]string, error) {
	config := make(map[string]string)
	file, err := os.Open(fileName)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		hashIndex := strings.Index(line, "#")
		if hashIndex != -1 {
			line := line[:hashIndex]
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		if len(value) >= 2 {
			first := value[0]
			last := value[len(value)-1]
			if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
				value = value[1 : len(value)-1]
			}
		}

		config[key] = value
	}

	if err = scanner.Err(); err != nil {
		return nil, err
	}

	return config, nil
}

// ConvertNetmaskToPrefix 将子网掩码转换为前缀长度
// 支持 IPv4 和 IPv6
func ConvertNetmaskToPrefix(maskStr string) (int, error) {
	// 解析 IP
	ip := net.ParseIP(maskStr)
	if ip == nil {
		return 0, fmt.Errorf("无效的 IP 地址: %s", maskStr)
	}

	// 创建 IPMask
	var mask net.IPMask
	if ip.To4() != nil {
		mask = net.IPMask(ip.To4())
	} else {
		mask = net.IPMask(ip)
	}

	// 使用标准库的 Size() 方法
	prefix, bits := mask.Size()
	if bits == 0 {
		return 0, fmt.Errorf("无效的子网掩码: %s", maskStr)
	}

	return prefix, nil
}

// 返回网卡配置文件里面的 IPADDR 和 PREFIX 值
func FetchIPAndPrefix(filename string) (string, string, error) {
	config, err := ParseIfcfg(filename)
	if err != nil {
		return "", "", err
	}

	var ipaddr, prefix string
	var ipFound, prefixFound bool

	if ip, ok := config["IPADDR"]; ok && ip != "" {
		ipaddr = ip
		ipFound = true
	}

	if p, ok := config["PREFIX"]; ok && p != "" {
		prefix = p
		prefixFound = true
	} else if netmask, ok := config["NETMASK"]; ok && netmask != "" {
		if prefixValue, err := ConvertNetmaskToPrefix(netmask); err == nil {
			prefix = fmt.Sprintf("%d", prefixValue)
			prefixFound = true
		}
	}

	if ipFound && prefixFound {
		return strings.TrimSpace(ipaddr), strings.TrimSpace(prefix), nil
	}

	return "", "", fmt.Errorf("Not found IPADDR and PREFIX")
}

// 匹配网卡是否在 map 配置里面
func checkNicInMap(kv map[string]string, nicName string, mac string) bool {
	if kv == nil || len(kv) == 0 {
		return false
	}

	mac = strings.TrimSpace(strings.ToLower(mac))
	if value, ok := kv["DEVICE"]; ok {
		if strings.TrimSpace(value) == strings.TrimSpace(nicName) {
			return true
		}
	}

	if value, ok := kv["NAME"]; ok {
		if strings.TrimSpace(value) == strings.TrimSpace(nicName) {
			return true
		}
	}

	if value, ok := kv["HWADDR"]; ok {
		hw := strings.TrimSpace(strings.ToLower(value))
		if hw == mac {
			return true
		}
	}

	return false
}

// 通过网卡名称，返回网卡对应的配置文件路径
