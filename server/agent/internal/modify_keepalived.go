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
