package tasks

import (
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/common/aes"
)

type MacvlanMonitor struct{}

func (c *MacvlanMonitor) Interval() time.Duration {
	return 3 * time.Second
}

func (c *MacvlanMonitor) RunAtInit() bool {
	return true
}

func getMacvlanFiles(dirPath string) ([]string, error) {
	if dirPath == "" {
		return nil, fmt.Errorf("parameter empty!")
	}

	dirInfo, err := os.Stat(dirPath)
	if err != nil {
		return nil, err
	}

	if !dirInfo.IsDir() {
		return nil, fmt.Errorf("%s not DIR!", dirPath)
	}

	entries, err := ioutil.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}

	var macvlanFiles []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		fileName := entry.Name()
		if strings.HasPrefix(fileName, "macvlan-") {
			macvlanFiles = append(macvlanFiles, fileName)
		}
	}

	return macvlanFiles, nil
}

type MacvlanParts struct {
	macvlan string
	parent  string
}

func parseMacvlanFilename(fileName string) (MacvlanParts, error) {
	var parts MacvlanParts
	if !strings.HasPrefix(fileName, "macvlan-") {
		return parts, fmt.Errorf("parameter error!")
	}

	rest := strings.TrimPrefix(fileName, "macvlan-")
	lastAtIdx := strings.LastIndex(rest, "@")
	if lastAtIdx == -1 {
		return parts, fmt.Errorf("parameter error!")
	}

	macvlan := rest[:lastAtIdx]
	parent := rest[lastAtIdx+1:]
	if macvlan == "" || parent == "" {
		return parts, fmt.Errorf("parameter error!")
	}

	parts.macvlan = macvlan
	parts.parent = parent

	return parts, nil
}

// 检查物理网卡是否存在
func IsPhysicalNicExists(nicName string) bool {
	sysPath := filepath.Join("/sys/class/net", nicName, "device")
	_, err := os.Stat(sysPath)
	if err != nil {
		return false
	}
	return true
}

// 检查虚拟网卡是否存在
func IsVirtualNicExists(macvlan, nicName string) bool {
	sysPath := filepath.Join("/sys/class/net", macvlan, fmt.Sprintf("lower_%s", nicName))
	_, err := os.Stat(sysPath)
	if err != nil {
		log.Warnf("sysPath = %s, err: %v", sysPath, err)
		return false
	}
	return true
}

func ReadEncryptedFile(filePath string) ([]string, error) {
	encContent, err := ioutil.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	encStr := strings.TrimSpace(string(encContent))
	if encStr == "" {
		return nil, fmt.Errorf("File: %s empty!", filePath)
	}

	plainBytes, err := aes.Decrypt(encStr)
	if err != nil {
		return nil, err
	}

	plainText := string(plainBytes)
	newlines := strings.Split(plainText, "\n")

	var validCmds []string
	for _, line := range newlines {
		trimmedLine := strings.TrimSpace(line)
		if trimmedLine != "" && !strings.HasPrefix(trimmedLine, "#") {
			validCmds = append(validCmds, trimmedLine)
		}
	}

	return validCmds, nil
}

func create_macvlan(macvlan, parent string) {
	fileName := filepath.Join(common.Config.Network.IPtablesPath, fmt.Sprintf("macvlan-%s@%s", macvlan, parent))
	cmds, err := ReadEncryptedFile(fileName)
	if err != nil {
		log.Warnf("Decrypt file: %s err: %v", fileName, err)
		return
	}

	for _, cmd := range cmds {
		runCmd := exec.Command("sh", "-c", cmd)
		if err := runCmd.Run(); err != nil {
			log.Warnf("Failed to run cmd: %s: %v", cmd, err)
		}
	}
}

func check_macvlan(macvlan, parent string) {
	if IsPhysicalNicExists(parent) { // 物理网卡存在
		if IsVirtualNicExists(macvlan, parent) { // 虚拟网卡也存在
			return
		} else {
			// 创建 macvlan
			create_macvlan(macvlan, parent)
		}
	}
}

func (c *MacvlanMonitor) Run() {
	fileNames, err := getMacvlanFiles(common.Config.Network.IPtablesPath)
	if err != nil || len(fileNames) == 0 {
		return
	}

	for _, filename := range fileNames {
		parts, err := parseMacvlanFilename(filename)
		if err == nil {
			go check_macvlan(parts.macvlan, parts.parent)
		}
	}
}
