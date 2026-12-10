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
	}

	info, err := cli.Info(context.Background())
	if err != nil {
		log.Errorf("cli.Info err:%s", err)
		return "", err
	}

	dockerRootDir = info.DockerRootDir
	log.Infof("DockerRootDir:%v", dockerRootDir)
	return dockerRootDir, nil
}

func parseConfigFile(fileName string) (map[string]interface{}, error) {
	dataBuf := make(map[string]interface{})
	buffer, err := readConfigFile(fileName)
	if err != nil {
		return dataBuf, err
	}
	if err = json.Unmarshal([]byte(buffer), &dataBuf); err != nil {
		log.Errorf("Json解析失败！error info:%v, buffer:%+v", err, string(buffer))
		return dataBuf, err
	}

	return dataBuf, nil
}

func readConfigFile(fileName string) ([]byte, error) {
	var data []byte
	rfile, err := os.Open(fileName)
	if err != nil {
		log.Errorf("open file err: %v", err)
		return data, err
	}
	defer rfile.Close()

	fileInfo, err := rfile.Stat()
	fileSize := fileInfo.Size()
	reader := bufio.NewReader(rfile)
	buffer := make([]byte, fileSize)
	if _, err := reader.Read(buffer); err != nil {
		log.Errorf("read file %v err: %v", fileName, err)
		return data, err
	}

	return buffer, nil
}

func writeConfigFile(fileName string, dataBuf map[string]interface{}) error {
	data, err := json.Marshal(dataBuf)
	// data, err := json.MarshalIndent(dataBuf, "", "\t")
	if err != nil {
		log.Errorf("json err: %v", err)
		return err
	}

	wfile, err := os.Create(fileName)
	if err != nil {
		log.Errorf("cannot create file: %v", fileName)
		return err
	}
	defer wfile.Close()

	_, err = wfile.Write(data)
	if err != nil {
		log.Errorf("cannot write json data to file: %v", err)
		return err
	}

	buffer, _ := readConfigFile(fileName)
	log.Tracef("read new file: %+v", string(buffer))
	return nil
}

