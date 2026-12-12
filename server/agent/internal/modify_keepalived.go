package internal

import (
	"bufio"
	"fmt"
	// "net"
	"os"
	"regexp"
	"strings"

	log "github.com/sirupsen/logrus"
)

// 修改keepalived配置中的vrrp_instance VI_1的interface字段
func modifyInterface(configPath, newInterface string) error {
	file, err := os.Open(configPath)
	if err != nil {
		return fmt.Errorf("打开配置文件失败: %v", err)
	}
	defer file.Close()

	// 获取文件信息以确定读取缓冲区大小
	fileInfo, err := file.Stat()
	if err != nil {
		return fmt.Errorf("获取文件信息失败: %v", err)
	}

	// 读取文件内容
	content := make([]byte, fileInfo.Size())
	_, err = file.Read(content)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %v", err)
	}

	// 正则匹配 vrrp_instance VI_1 块中的 interface 行
	re := regexp.MustCompile(`(vrrp_instance VI_1\s*\{\s*.*?interface\s+)\S+`)
	newContent := re.ReplaceAllStringFunc(string(content), func(match string) string {
		// 替换interface后的旧值为新值
		return regexp.MustCompile(`interface\s+\S+`).ReplaceAllString(match, "interface "+newInterface)
	})

	// 关闭文件后重新以可写方式打开
	file.Close()
	file, err = os.OpenFile(configPath, os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("打开文件失败: %v", err)
	}
	defer file.Close()

	// 写入修改后的内容
	_, err = file.WriteString(newContent)
	if err != nil {
		return fmt.Errorf("写入配置文件失败: %v", err)
	}

	return nil
}

/*
// 解析keepalived.conf，提取 unicast_src_ip值
// 参数：configPath - 配置文件路径；
// 返回：unicast_src_ip的值，错误信息
func parseUnicastSrcIP(configPath string) (string, error) {
	// 打开配置文件
	file, err := os.Open(configPath)
	if err != nil {
		return "", fmt.Errorf("打开配置文件失败: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "unicast_src_ip") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				return strings.TrimSpace(parts[1]), nil
			}
			return "", fmt.Errorf("unicast_src_ip配置格式错误: %s", line)
		}
	}

	// 检查scanner是否出错
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("读取配置文件失败: %w", err)
	}

	// 未找到unicast_src_ip配置
	return "", fmt.Errorf("未找到unicast_src_ip配置")
}
// */

// 解析keepalived.conf，提取interface 值
// 参数：configPath - 配置文件路径；
// 返回：interface 的值，错误信息
func parseInterface(configPath string) (string, error) {
	// 打开配置文件
	file, err := os.Open(configPath)
	if err != nil {
		return "", fmt.Errorf("打开配置文件失败: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "interface") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				return strings.TrimSpace(parts[1]), nil
			}
			return "", fmt.Errorf("interface 配置格式错误: %s", line)
		}
	}

	// 检查scanner是否出错
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("读取配置文件失败: %w", err)
	}

	// 未找到interface配置
	return "", fmt.Errorf("未找到interface配置")
}

/*
// 根据IP地址查找对应的网卡名称
// 参数：ipStr - 目标IP地址（IPv4）
// 返回：网卡名（如eth0），错误信息
func getNicNameByIP(ipStr string) (string, error) {
	// 解析IP字符串为net.IP类型
	targetIP := net.ParseIP(ipStr)
	if targetIP == nil {
		return "", fmt.Errorf("IP地址格式错误: %s", ipStr)
	}
	// 只处理IPv4
	if targetIP.To4() == nil {
		return "", fmt.Errorf("仅支持IPv4地址，当前IP: %s", ipStr)
	}

	// 获取系统所有网络接口
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", fmt.Errorf("获取网络接口失败: %w", err)
	}

	// 遍历每个接口，匹配IP
	for _, iface := range interfaces {
		// 跳过禁用的接口
		if iface.Flags&net.FlagUp == 0 {
			continue
		}

		// 获取接口的所有地址
		addrs, err := iface.Addrs()
		if err != nil {
			fmt.Printf("警告：获取接口%s地址失败: %v\n", iface.Name, err)
			continue
		}

		// 解析每个地址，匹配目标IP
		for _, addr := range addrs {
			// 解析CIDR格式（如10.20.31.29/24）
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}

			// 对比IPv4地址（忽略子网掩码）
			if ipNet.IP.To4() != nil && ipNet.IP.Equal(targetIP) {
				return iface.Name, nil
			}
		}
	}

	return "", fmt.Errorf("未找到绑定IP %s的网卡", ipStr)
}
// */

func ModifyInterface(newInterface string) {
	configPath := "/etc/keepalived/keepalived.conf"
	/*
		interfaceName := newInterface
		ip, err := parseUnicastSrcIP(configPath)
		if err == nil {
			nicName, err := getNicNameByIP(ip)
			if err == nil {
				interfaceName = nicName
			} else {
				log.Warnf("Get ip %s nic err: %v", ip, err)
			}
		} else {
			log.Warnf("Get  unicast_src_ip  err: %v", err)
		}
	*/

	err := modifyInterface(configPath, newInterface)
	if err != nil {
		log.Warnf("modify keepalived config err: %v", err)
	}
}

func GetKAInterface() string {
	configPath := "/etc/keepalived/keepalived.conf"
	nicName, err := parseInterface(configPath)
	if err != nil {
		return ""
	}
	return nicName
}
