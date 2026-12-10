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

func modifyEnvs(dataBuf map[string]interface{}, envs []string) {
	if data, ok := dataBuf["Config"].(map[string]interface{}); ok {
		if env, ok := data["Env"]; ok {
			log.Debugf("old env:%+v, new env:%+v", env, envs)
			dataBuf["Config"].(map[string]interface{})["Env"] = envs
		}
	}
}

/*
 * IPC 共享， 修改 IPC 配置信息
 * /config.v2.json 里面的 ShmPath 路径
 * /hostconfig.json 里面的 IpcMode 字段
 * "IpcMode":"container:f9873b27177a53b2b6a6da561fe9d56cc7508528a25ac0109c29f000daa11ae2"
 * "ShmPath":"/var/lib/docker/containers/f9873b27177a53b2b6a6da561fe9d56cc7508528a25ac0109c29f000daa11ae2/mounts/shm"
 * 其中 f9873b27177a53b2b6a6da561fe9d56cc7508528a25ac0109c29f000daa11ae2 为基准容器的容器ID
 */
func modifyIPC(dataBuf map[string]interface{}, containerId string, baseIPCID string) {
	baseIPCID = strings.TrimSpace(baseIPCID)
	dir, err := getDockerRootDir()
	if err != nil {
		log.Warnf("getDockerRootDir error: %v", err)
		return
	}

	// 修改 config.v2.json 里面的 ShmPath
	shmPathValue := filepath.Join(dir, "containers", baseIPCID, "mounts", "shm")
	if len(baseIPCID) == 0 {
		shmPathValue = ""
	}
	_, ok := dataBuf["ShmPath"].(string)
	if ok {
		dataBuf["ShmPath"] = shmPathValue
	}

	// 修改 IpcMode
	hostconfigPath := filepath.Join(dir, "containers", containerId, "hostconfig.json")
	if _, err := os.Stat(hostconfigPath); os.IsNotExist(err) {
		log.Warnf("find file : %s error!, err: %v", hostconfigPath, err)
		return
	}

	hostconfigDataBuf, err := parseConfigFile(hostconfigPath)
	if err != nil {
		log.Warnf("parseConfigFile: %s, err: %v", hostconfigPath, err)
		return
	}

	ipcModeValue := "container:" + baseIPCID
	if len(baseIPCID) == 0 {
		ipcModeValue = "private"
	}
	_, hok := hostconfigDataBuf["IpcMode"].(string)
	if hok {
		hostconfigDataBuf["IpcMode"] = ipcModeValue
	}
	if err = writeConfigFile(hostconfigPath, hostconfigDataBuf); err != nil {
		log.Warnf("update %s, err: %v", hostconfigPath, err)
		return
	}

	return
}

func modifyMounts(dataBuf map[string]interface{}, mounts map[string]*pb.Mount) {
	data, ok := dataBuf["MountPoints"].(map[string]interface{})
	log.Debugf("old mounts:%+v, new mounts:%+v", data, mounts)
	if ok {
		var deleteKey []string
		for k, v := range data {
			// k不在新数据内
			if _, ok := mounts[k]; !ok {
				deleteKey = append(deleteKey, k)
			} else {
				// 替换value
				if value, ok := v.(map[string]interface{}); ok {
					value["RW"] = !mounts[k].ReadOnly
					value["Source"] = mounts[k].Source
					value["Type"] = mounts[k].Type
					if spec, ok := value["Spec"].(map[string]interface{}); ok {
						spec["ReadOnly"] = mounts[k].ReadOnly
						spec["Source"] = mounts[k].Source
						spec["Type"] = mounts[k].Type
					}
					data[k] = value
				}
			}
		}

		// 删除新数据内没有的key
		for _, k := range deleteKey {
			delete(data, k)
		}

		for k, v := range mounts {
			// 新增
			if _, ok := data[k]; !ok {
				spec := make(map[string]interface{})
				spec["ReadOnly"] = v.ReadOnly
				spec["Source"] = v.Source
				spec["Type"] = v.Type
				spec["Target"] = k
				m := make(map[string]interface{})
				m["RW"] = !v.ReadOnly
				m["Source"] = v.Source
				m["Type"] = v.Type
				m["Destination"] = k
				m["Spec"] = spec
				m["SkipMountpointCreation"] = true
				m["Propagation"] = "rprivate"
				m["Driver"] = ""
				m["Name"] = ""
				data[k] = m
			}
		}
	}
}

func ModifyContainerConfig(containerId string, which int, envs []string, mounts map[string]*pb.Mount) error {
	dir, err := getDockerRootDir()
	if err != nil {
		return err
	}

	fileName := dir + "/containers/" + containerId + "/config.v2.json"
	if _, err := os.Stat(fileName); os.IsNotExist(err) {
		return err
	}

	log.Infof("fileName:%v", fileName)
	dataBuf, err := parseConfigFile(fileName)
	if err != nil {
		return err
	}

	// modify envs
	if which&EnvBit != 0 {
		log.Debugf("modify %v envs", containerId)
		modifyEnvs(dataBuf, envs)
	}

	// modify mounts
	if which&MountBit != 0 {
		log.Debugf("modify %v mounts", containerId)
		modifyMounts(dataBuf, mounts)
	}

	// modify ipc
	if which&IpcBit != 0 {
		outCfg, err := litedb.GetContainerOutConfig(containerId)
		if err != nil {
			log.Warnf("config GetContainerOutConfig id: %v, err:%v", containerId, err)
		} else {
			modifyIPC(dataBuf, containerId, outCfg.Config.IpcID)
		}
	}

	if err := writeConfigFile(fileName, dataBuf); err != nil {
		return err
	}

	cmd := exec.Command("/bin/bash", "-c", "systemctl restart docker; sleep 1")
	err = cmd.Run()
	log.Debugf("CMD[%s]", cmd)
	if err != nil {
		log.Warnf("CMD[%s] error=%v", cmd, err)
	}

	return err
}

// 设置容器磁盘限制
func readSysFile(filename string) (string, error) {
	data, err := ioutil.ReadFile(filename)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func getDevID() ([]string, error) {
	var id []string
	sysPath := "/sys/block/*/dev"
	paths, err := filepath.Glob(sysPath)
	if err != nil || len(paths) == 0 {
		return id, err
	}
	for _, path := range paths {
		devid, err := readSysFile(path)
		if err != nil {
			continue
		}
		id = append(id, devid)
	}
	return id, nil
}

// getNonLoopBlockDeviceKeys 返回宿主机块设备 major:minor（排除 loop*）。
// 根盘若落在 upper loop 上，另由 BlkioDeviceKeyForUpperImageLoop 补一条；额外数据盘仍由 applyExtraDiskBlkioLimits 写各自 loop。
func getNonLoopBlockDeviceKeys() ([]string, error) {
	paths, err := filepath.Glob("/sys/block/*/dev")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, path := range paths {
		blockName := filepath.Base(filepath.Dir(path))
		if strings.HasPrefix(blockName, "loop") {
			continue
		}
		devid, err := readSysFile(path)
		if err != nil || devid == "" {
			continue
		}
		ids = append(ids, devid)
	}
	return ids, nil
}

// isLoopBlockDevKey major:minor 中 major==7 视为 loop；getDevID 回退时跳过，
// 避免把「所有 loop」误设为根盘限速（额外盘 loop 由 applyExtraDiskBlkioLimits 单独写）。
func isLoopBlockDevKey(devid string) bool {
	parts := strings.Split(strings.TrimSpace(devid), ":")
	if len(parts) != 2 {
		return false
	}
	maj, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return false
	}
	return maj == 7
}

func SetContainerDiskLimit(key, containerID string, value string) error {
	file, ok := setters[key]
	if !ok {
		log.Warnf("invalid key: %s", key)
		return errors.New("invalid key: " + key)
	}
	log.Infof("SetContainerDiskLimit start key=%s containerID=%s value=%s", key, containerID, value)

	var numValue int64
	var err error
	switch {
	case key == "disk_rbw" || key == "disk_wbw":
		var num float64
		num, err = strconv.ParseFloat(value, 64)
		num = math.Round(num * 1024 * 1024)
		numValue = int64(num)
	case key == "disk_rio" || key == "disk_wio":
		var num int64
		num, err = strconv.ParseInt(value, 10, 32)
		numValue = num
	default:
		return errors.New("unsupported key type")
	}

	if err != nil {
		log.Warnf("invalid value %s for key %s: %v", value, key, err)
		return fmt.Errorf("invalid value %s for key %s: %v", value, key, err)
	}

	/*
		device, err := findProcessDevice(containerID)
		if err != nil {
			return err
		}
	*/

	path := filepath.Join("/sys/fs/cgroup/blkio/docker", containerID, file)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		log.Warnf("SetContainerDiskLimit cgroup path not found key=%s containerID=%s path=%s", key, containerID, path)
		return fmt.Errorf("cgroup path not found")
	}

	devSet := make(map[string]struct{})

	nonLoop, err := getNonLoopBlockDeviceKeys()
	if err != nil {
		log.Warnf("getNonLoopBlockDeviceKeys: %v", err)
	}
	log.Infof("SetContainerDiskLimit nonLoopCount=%d key=%s containerID=%s", len(nonLoop), key, containerID)
	for _, id := range nonLoop {
		devSet[id] = struct{}{}
	}
	if len(nonLoop) == 0 {
		all, _ := getDevID()
		log.Infof("SetContainerDiskLimit fallbackAllDevIDCount=%d key=%s containerID=%s", len(all), key, containerID)
		for _, id := range all {
			if !isLoopBlockDevKey(id) {
				devSet[id] = struct{}{}
			}
		}
	}
	if rootLoopKey, err := BlkioDeviceKeyForUpperImageLoop(containerID); err != nil {
		log.Warnf("BlkioDeviceKeyForUpperImageLoop err containerID=%s: %v", containerID, err)
	} else {
		log.Infof("BlkioDeviceKeyForUpperImageLoop containerID=%s rootLoopKey=%s", containerID, rootLoopKey)
		if rootLoopKey != "" {
			devSet[rootLoopKey] = struct{}{}
		}
	}

	log.Infof("SetContainerDiskLimit finalDevSetCount=%d key=%s containerID=%s numValue=%d path=%s", len(devSet), key, containerID, numValue, path)
	// blkio.throttle.*_bps_device 通常要求“一次写一行”，不能一次写入多行；
	// 这里对每个设备单独写入，避免只处理第一行导致丢条目。
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		log.Warnf("SetContainerDiskLimit open failed key=%s containerID=%s path=%s err=%v", key, containerID, path, err)
		return err
	}
	defer f.Close()

	ids := make([]string, 0, len(devSet))
	for devid := range devSet {
		ids = append(ids, devid)
	}
	sort.Strings(ids)
	for _, devid := range ids {
		line := fmt.Sprintf("%s %d\n", devid, numValue)
		if _, err := f.WriteString(line); err != nil {
			log.Warnf("SetContainerDiskLimit write failed key=%s containerID=%s path=%s line=%q err=%v", key, containerID, path, line, err)
			return err
		}
	}
	log.Infof("SetContainerDiskLimit done key=%s containerID=%s path=%s", key, containerID, path)
	return nil
}

/*
func findProcessDevice(containerID string) (string, error) {
	// 通过容器进程的cgroup信息查找
	cgroupPath := filepath.Join("/sys/fs/cgroup/blkio/docker", containerID, "blkio.throttle.io_serviced")
	data, err := ioutil.ReadFile(cgroupPath)
	if err != nil {
		return "", err
	}

	// 解析IO操作最多的设备
	deviceMap := make(map[string]int)
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		var devMajor, devMinor, count int
		_, err := fmt.Sscanf(scanner.Text(), "%d:%d Read %d", &devMajor, &devMinor, &count)
		if err != nil {
			continue
		}
		device := fmt.Sprintf("%d:%d", devMajor, devMinor)
		deviceMap[device] += count
	}

	// 找出使用最多的设备
	maxCount := 0
	var activeDevice string
	for dev, count := range deviceMap {
		if count > maxCount {
			maxCount = count
			activeDevice = dev
		}
	}

	if activeDevice == "" {
		return "", fmt.Errorf("can not find io device")
	}
	return activeDevice, nil
}
// */

/*
func setContainerNetWbw(netWbw float64, containerPid string) error {
	// 加载ifb模块
	if err := exec.Command("modprobe", "ifb").Run(); err != nil {
		log.Infof("ifb mod loaded failed: %v", err)
		return err
	}
	return nil
}
// */

/*
func setContainerNetRbw(netRbw float64, containerPid string) error {
	rateMbit := int(netRbw * 8)                 // 大B转小b
	latency := 100 * time.Millisecond.Seconds() // 0.1s
	burst := int(float64(rateMbit*1e6) * latency)
	tcArgs := []string{
		"-t", fmt.Sprintf("%s", containerPid),
		"-n",
		"tc", "qdisc", "replace", // 使用 replace 避免重复 add/del
		"dev", "eth0", "root",
		"tbf",
		"rate", fmt.Sprintf("%dmbit", rateMbit),
		"latency", fmt.Sprintf("%.1fms", latency),
		"burst", fmt.Sprintf("%d", burst),
	}
	cmd := exec.Command("nsenter", tcArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		log.Infof("set container:%s netrbw err: %v", containerPid, err)
		return err
	}
	return nil
}
// */

func CompareMounts(src, dst []*pb.Mount) (map[string]*pb.Mount, bool) {
	srcMap := make(map[string]*pb.Mount)
	dstMap := make(map[string]*pb.Mount)
	for _, v := range src {
		if v != nil {
			srcMap[v.Target] = v
		}
	}

	for _, v := range dst {
		if v != nil {
			dstMap[v.Target] = v
		}
	}

	if len(srcMap) != len(dstMap) {
		return dstMap, false
	}

	// compare key
	for k := range srcMap {
		if _, ok := dstMap[k]; !ok {
			return dstMap, false
		}
	}

	//  compare value
	for k, v := range srcMap {
		m := dstMap[k]
		if v != nil && m != nil {
			if v.Source != m.Source || v.Target != m.Target || v.ReadOnly != m.ReadOnly || v.Type != m.Type {
				return dstMap, false
			}
		} else if v != m { // nil -- !nil
			return dstMap, false
		}
	}

	return nil, true
}
