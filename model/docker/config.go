package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/ioutil"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	// "time"

	log "github.com/sirupsen/logrus"

	"scmc/model/litedb"
	pb "scmc/rpc/pb/container"
)

var dockerRootDir string

const (
	NoneBit  = 0
	EnvBit   = 1
	MountBit = 2
	IpcBit   = 4
)

var setters = map[string]string{
	"disk_wio": "blkio.throttle.write_iops_device",
	"disk_rio": "blkio.throttle.read_iops_device",
	"disk_rbw": "blkio.throttle.read_bps_device",
	"disk_wbw": "blkio.throttle.write_bps_device",
}

func getDockerRootDir() (string, error) {
	if dockerRootDir != "" {
		return dockerRootDir, nil
	}

	cli, err := Client()
	if err != nil {
		log.Errorf("docker.Client err:%s", err)
		return "", err
