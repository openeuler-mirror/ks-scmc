package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/ioutil"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"syscall"

	// "reflect"
	"bufio"
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/jsonmessage"
	"github.com/google/uuid"
	"github.com/shirou/gopsutil/mem"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/model/authz"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/iptables"
	"scmc/model/kysec"
	"scmc/model/litedb"
	"scmc/model/opensnitch"
	"scmc/rpc"
	pb "scmc/rpc/pb/container"
	"scmc/rpc/pb/logging"
	secpb "scmc/rpc/pb/security"
	"scmc/server/args"
)

const (
	// defaultCPUShares   = 1024
	maxCPUShares       = 3072
	maxBlkioWeight     = 1000
	defaultBlkioWeight = 0
	bufSize            = 4 * 1024 * 1024
	dockerTimeout      = 10 * time.Minute
	hostsPath          = "/var/lib/docker/containers"
)

// --cpushares不设置的话，docker默认是1024
// 优先级为1,设置为默认值的1.25倍
// 优先级为2,设置为默认值的1.5倍
// 优先级为3,设置为默认值的2倍
// 优先级为4,设置为默认值的2.5倍
// 优先级为5,设置为默认值的3倍
var cpuShareMap = map[int64]int64{
	1: 1280,
	2: 1536,
	3: 2048,
	4: 2560,
	5: maxCPUShares,
}

var blkioWeightMap = map[int64]uint16{
	1: 600,
	2: 700,
	3: 800,
	4: 900,
	5: maxBlkioWeight,
}

// defaultShellPaths 常见 shell 可执行文件路径，用于检查容器内是否存在
var defaultShellPaths = []string{
	"/bin/bash", "/bin/sh", "/bin/dash", "/bin/ash", "/bin/zsh",
}

// buildProcProtectionHashes 根据 ExeList 与 defaultShellPaths 中不在 ExeList 的路径，计算容器内可执行文件的 MD5 白名单 hash。
// strictExeList 为 true 时，ExeList 中任一路径取 MD5 失败则返回错误；为 false 时仅跳过该路径并打日志。
func buildProcProtectionHashes(containerID string, exeList []string, strictExeList bool) ([]string, error) {
	var hashes []string
	exeSet := make(map[string]struct{}, len(exeList))
	for _, p := range exeList {
		exeSet[p] = struct{}{}
		h, err := docker.ContainerFileMD5(containerID, p)
		if err != nil {
			log.Warnf("ContainerFileMD5 path=%v err=%v", p, err)
			if strictExeList {
				return nil, err
			}
			continue
		}
		hashes = append(hashes, h)
	}
	for _, p := range defaultShellPaths {
		if _, exists := exeSet[p]; exists {
			continue
		}
		h, err := docker.ContainerFileMD5(containerID, p)
		if err != nil {
			log.Warnf("ContainerFileMD5 shell path=%v err=%v", p, err)
			continue
		}
		hashes = append(hashes, h)
	}
	return hashes, nil
}

// 磁盘优先级=>blkioWeigh
func toBlkioWeight(diskPrio int64) uint16 {
	if diskPrio <= 0 {
		return defaultBlkioWeight
	}
	if v, ok := blkioWeightMap[diskPrio]; ok {
		return uint16(v)
	}
	return defaultBlkioWeight
}

// blkioWeight => 磁盘优先级
func fromBlkioWeight(blkioWeight uint16) int64 {
	if blkioWeight <= defaultBlkioWeight {
		return 0
	}
	for k, v := range blkioWeightMap {
		if v == blkioWeight {
			return k
		}
	}
	return 0
}

var (
	defaultCPUShares        int64 = 1280
	updateContainerFlagFile       = filepath.Join(common.Config.Network.IPtablesPath, "updateIptables.flag")
)

func toCPUShares(cpuPrio int64) int64 {
	// 小于等于0,或大于5都返回defaultCPUShares
	if cpuPrio <= 0 || cpuPrio > 5 {
		return defaultCPUShares
	}
	if v, ok := cpuShareMap[cpuPrio]; ok {
		return v
	}
	return defaultCPUShares
}

// 1,3,5 表示低中高, 默认设置为低
func fromCPUShares(cpuShares int64) int64 {
	if cpuShares <= defaultCPUShares {
		return 1
	}
	for k, v := range cpuShareMap {
		if v == cpuShares {
			return k
		}
	}
	return 1
}

func dockerResourceConfig(in *pb.ResourceLimit) container.Resources {
	var r container.Resources

	if in != nil {
		r.NanoCPUs = int64(in.CpuLimit * 1e9)
		if r.NanoCPUs == 0 {
			r.NanoCPUs = int64(numCPU()) * 1e9
		}
		r.CPUShares = toCPUShares(in.CpuPrio)
		r.BlkioWeight = toBlkioWeight(in.DiskPrio)
		r.Memory = int64(in.MemoryLimit * megaBytes)
		r.MemoryReservation = int64(in.MemorySoftLimit * megaBytes)
		r.MemorySwap = -1 // prevent contaienr start error
	}

	return r
}

func ensureImage(imageRef string) error {
	_, err := docker.IsImageExist(imageRef)
	if err != nil {
		log.Infof("docker.IsImageExist err=%v", err)
		return rpc.ErrInternal
	}

	return nil
}

type ContainerServer struct {
	pb.UnimplementedContainerServer
}

// 确认是否为 IPC 容器, 如果为 IPC 容器就不展示出来
func (s *ContainerServer) isIpcContainer(id string) bool {
	cfg, err := litedb.GetIpcConfigByID(id)
	if err != nil {
		return false
	}
	// 记录不存在的时候 cfg 和 err 都为 nil
	if cfg == nil {
		return false
	}

	return true
}

// 容器记录不再数据库中不展示
func (s *ContainerServer) isContainerCreateByShell(id string) bool {
	_, err := litedb.GetContainerConfig(id)
	if err != nil { // 不存在数据库记录，说明非我们客户端创建
		return true
	}
	return false
}

func (s *ContainerServer) appEntrySync(app_run bool, name string) {
	nodes, err := db.ListNodes()
	if err != nil {
		return
	}

	for _, node := range nodes {
		sync := pb.SyncAppEntryRequest{
			AppRun: app_run,
			Name:   name,
			Vip:    common.Config.Controller.VirtualIP,
		}
		conn, err := getAgentConn(node.Address)
		if err != nil {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
			defer cancel()
			pb.NewContainerClient(conn).SyncAppConfig(ctx, &sync)
		}()
	}
}

// 容器中运行的 app 数
func (s *ContainerServer) runAppCnt(ctx context.Context, containerID string) int {
	if containerID == "" {
		return 0
	}

	entries, err := litedb.ListAppEntry(containerID)
	if err != nil {
		return 0
	}

	var cnt int
	for _, e := range entries {
		if appIsRunning(ctx, e.IDResponse) {
			cnt = cnt + 1
		}
	}
	return cnt
}

func containerListStateOverride(containerID, dockerState string) string {
	if litedb.HasPendingDiskResizeTask(containerID) {
		return "maintenance"
	}
	if outCfg, err := litedb.GetContainerOutConfig(containerID); err == nil && outCfg.Config.DiskResizeMaint {
		return "maintenance"
	}
	return dockerState
}

func setContainerDiskResizeMaint(containerID, containerName string, on bool) {
	outCfg, err := litedb.GetContainerOutConfig(containerID)
	if err != nil {
		if !on {
			return
		}
		cn := strings.TrimSpace(containerName)
		if cn == "" {
			cn = containerID
		}
		outCfg = &litedb.ContainerOutConfig{
			ContainerID:   containerID,
			ContainerName: cn,
			Config: litedb.KyConfig{
				DiskResizeMaint: true,
			},
		}
		_ = litedb.CreateContainerOutConfig(outCfg)
		return
	}
	if outCfg.Config.DiskResizeMaint == on {
		return
	}
	outCfg.Config.DiskResizeMaint = on
	_ = litedb.UpdateContainerOutConfig(outCfg)
}

func doExtraDiskCapacityResizes(containerID, containerName, uuid string, inspectDisks, effectiveDisks []*pb.ContainerDisk) error {
	const extraDiskSizeEps = 0.5
	maint := false
	defer func() {
		if maint {
			setContainerDiskResizeMaint(containerID, containerName, false)
		}
	}()
	for _, d := range effectiveDisks {
		if d == nil {
			continue
		}
		var oldSize = -1.0
		for _, od := range inspectDisks {
			if od == nil {
				continue
			}
			if sanitizeExtraDiskName(strings.TrimSpace(od.Name)) == sanitizeExtraDiskName(strings.TrimSpace(d.Name)) {
				oldSize = od.SizeMb
				break
			}
		}
		if oldSize < 0 {
			continue
		}
		if math.Abs(oldSize-d.SizeMb) <= extraDiskSizeEps {
			continue
		}
		if !maint {
			setContainerDiskResizeMaint(containerID, containerName, true)
			maint = true
		}
		if err := ResizeExtraDiskImage(containerID, uuid, d.Name, d.SizeMb); err != nil {
			return err
		}
	}
	return nil
}

func (s *ContainerServer) List(ctx context.Context, in *pb.ListRequest) (*pb.ListReply, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	stats, err := getContainerStats()
	if err != nil {
		log.Warnf("getContainerStats: %v", err)
	}

	opts := types.ContainerListOptions{All: in.GetListAll(), Size: true}
	containers, err := cli.ContainerList(context.Background(), opts)
	if err != nil {
		log.Warnf("ContainerList: %v", err)
		return nil, rpc.ErrInternal
	}

	var reply pb.ListReply
	for _, c := range containers {
		if s.isIpcContainer(c.ID) || s.isContainerCreateByShell(c.ID) { // 过滤掉 IPC 容器 和 非客户创建的容器
			continue
		}

		appCheckCtx, appCheckCancel := context.WithTimeout(context.Background(), 2*time.Second)
		appScriptPresent := containerAppScriptPresent(appCheckCtx, cli, c.ID)
		appCheckCancel()

		info := pb.ContainerInfo{
			Id:               c.ID,
			Image:            c.Image,
			ImageId:          c.ImageID,
			Command:          c.Command,
			State:            containerListStateOverride(c.ID, c.State),
			Created:          c.Created,
			Started:          containerStartedTime(ctx, cli, &c),
			Name:             containerName(c.Names),
			ActiveApps:       int64(s.runAppCnt(ctx, c.ID)),
			AppScriptPresent: appScriptPresent,
			ResourceStat:     containerResourceStat(stats, &c),
		}

		// 用户要求 CPU 使用率不能超过 100%, 这里计算一个平均值
		inspectCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		// 默认使用主机总CPU核心数作为基准
		cpuBase := float64(numCPU())
		memoryLimit := int64(0)
		memoryUsageRatio := 0.0
		memoryUsage := info.ResourceStat.MemStat.Used // 这里单位为MB

		// 尝试从容器配置中获取CPU限制（若有）
		containerInfo, err := cli.ContainerInspect(inspectCtx, c.ID)
		if err == nil && containerInfo.HostConfig != nil && containerInfo.HostConfig.NanoCPUs > 0 {
			cpuBase = float64(containerInfo.HostConfig.NanoCPUs) / 1e9
			memoryLimit = containerInfo.HostConfig.Memory // 单位为字节
		}

		// 计算内存使用
		if memoryLimit > 0 {
			memoryUsageRatio = memoryUsage / float64(memoryLimit/megaBytes)
			if memoryUsageRatio > 1.0 {
				memoryUsageRatio = 1.0
			}
		}

		// 计算CPU核心使用率（相对于基准值）并限制上限为100%
		cpuUsage := info.ResourceStat.CpuStat.CoreUsed / cpuBase
		if cpuUsage > 1.0 {
			cpuUsage = 1.0
		}

		info.ResourceStat.MemStat.Limit = float64(memoryLimit / megaBytes)
		info.ResourceStat.MemStat.Percentage = memoryUsageRatio
		info.ResourceStat.CpuStat.CoreUsed = cpuUsage
		// DiskLimit 以数据库中的最新配置为准，避免仅依赖容器 label 导致修改后返回旧值
		if outCfg, err := litedb.GetContainerOutConfig(c.ID); err == nil && outCfg != nil && outCfg.Config.DiskLimit > 0 {
			info.ResourceStat.DiskStat.Limit = outCfg.Config.DiskLimit
		}

		if c.State == "running" {
			if fsTotalMB, fsUsedMB, err := getFSSizeMB(c.ID); err == nil {
				info.ResourceStat.DiskStat.Used = fsUsedMB
				info.ResourceStat.DiskStat.Total = fsTotalMB
				if info.ResourceStat.DiskStat.Limit > 0 && info.ResourceStat.DiskStat.Limit > fsTotalMB {
					info.ResourceStat.DiskStat.Limit = fsTotalMB
				}
			}
		}

		reply.Containers = append(reply.Containers, &pb.NodeContainer{Info: &info})
	}

	return &reply, nil
}

func (s *ContainerServer) getHostIps(nodeid int64) ([]string, error) {
	var result []string

	vip, err := getVIPAddr()
	if err != nil {
		log.Warnf("get platform vip failed, err: %v", err)
	} else {
		result = append(result, vip)
	}

	n, err := db.QueryNodeByID(nodeid)
	if err != nil {
		log.Warnf("get platform nodeip failed, err: %v", err)
		return result, err
	} else {
		result = append(result, n.Address)
	}

	return result, nil
}

// 获取所有运行中容器的 IP 地址
func (s *ContainerServer) getContainerIps(curContainerId string) ([]string, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	containers, err := cli.ContainerList(context.Background(), types.ContainerListOptions{})
	if err != nil {
		return nil, fmt.Errorf("get container list: %w", err)
	}

	var result []string
	for _, container := range containers {

		// 如果为当前容器，则跳过该容器
		if container.ID == curContainerId {
			continue
		}

		// 获取容器详细信息
		inspect, err := cli.ContainerInspect(context.Background(), container.ID)
		if err != nil {
			continue // 跳过无法获取详情的容器
		}

		// 提取主网络 IP
		networkSettings := inspect.NetworkSettings
		if networkSettings != nil {
			for _, network := range networkSettings.Networks {
				if network.IPAddress != "" {
					result = append(result, network.IPAddress)
					break
				}
			}
		}
	}

	return result, nil
}

// defaultDiskLimitMB 默认磁盘限制大小（5GB，对应单位 MB）
const defaultDiskLimitMB = 5 * 1024.0

// maxDiskLimitMB 最大磁盘限制大小（1000GB，对应单位 MB）
const maxDiskLimitMB = 1000 * 1024.0

// setDiskLimit 根据资源限制为容器设置磁盘大小限制：
// - 后端内部单位统一为 MB
// - 如果 resourceLimit 为空或 DiskLimit <= 0，则使用默认值 5GB
// - 同时会把最终使用的值写回 resourceLimit，保证配置持久化并可在前端 Inspect 到
func (s *ContainerServer) setDiskLimit(nodeid int64, containerID string, resourceLimit *pb.ResourceLimit) error {
	if resourceLimit == nil {
		resourceLimit = &pb.ResourceLimit{}
	}

	if resourceLimit.DiskLimit <= 0 {
		resourceLimit.DiskLimit = defaultDiskLimitMB
	}

	// 验证最大值：1000GB
	if resourceLimit.DiskLimit > maxDiskLimitMB {
		return fmt.Errorf("磁盘限制大小超过最大值: %.2f MB (最大允许: %.2f MB)", resourceLimit.DiskLimit, maxDiskLimitMB)
	}

	// 设置磁盘限制：创建镜像文件、挂载、创建软链接
	if err := setupContainerDiskLimit(containerID, resourceLimit.DiskLimit); err != nil {
		log.Errorf("SetupContainerDiskLimit failed, node=%v container=%v err=%v", nodeid, containerID, err)
		return err
	}

	log.Debugf("SetupContainerDiskLimit succeed, node=%v container=%v size=%.2fMB", nodeid, containerID, resourceLimit.DiskLimit)
	return nil
}

// updateDiskLimit 统一处理 Update 接口里的磁盘大小限制变更逻辑
// 约束：
// - 仅当 in.ResourceLimit.DiskLimit > 0 时处理
// - 容器运行中不允许修改（返回错误，导致 Update 失败）
// - 容器关闭状态：已有则扩/缩容；没有则创建磁盘限制
// 注意：仅当真正修改磁盘限制且执行失败时才返回 error；其他情况返回 nil
func (s *ContainerServer) updateDiskLimit(cli *client.Client, in *pb.UpdateRequest, inspectConfigs *pb.ContainerConfigs) error {
	if cli == nil || in == nil {
		return fmt.Errorf("更新磁盘限制时参数错误")
	}
	if in.ResourceLimit == nil {
		return nil
	}
	if in.ContainerId == "" || in.ResourceLimit.DiskLimit <= 0.0 {
		// 未设置磁盘限制或不需要修改，视为成功
		return fmt.Errorf("更新磁盘限制时参数错误")
	}

	// 验证最大值：1000GB
	if in.ResourceLimit.DiskLimit > maxDiskLimitMB {
		return fmt.Errorf("磁盘限制大小超过最大值: %.2f MB (最大允许: %.2f MB)", in.ResourceLimit.DiskLimit, maxDiskLimitMB)
	}

	oldDiskLimit := 0.0
	if inspectConfigs != nil && inspectConfigs.ResourceLimit != nil {
		oldDiskLimit = inspectConfigs.ResourceLimit.DiskLimit
	}
	if oldDiskLimit == in.ResourceLimit.DiskLimit {
		log.Infof("DiskLimit not changed, container=%v", in.ContainerId)
		return nil
	}

	info, err := cli.ContainerInspect(context.Background(), in.ContainerId)
	if err != nil {
		log.Warnf("UpdateDiskLimit ContainerInspect failed: container=%v err=%v", in.ContainerId, err)
		return fmt.Errorf("获取容器属性失败: %v", err)
	}
	if info.State != nil && info.State.Running {
		log.Warnf("Container is running, cannot change disklimit")
		err := fmt.Errorf("容器正在运行中，无法修改磁盘大小限制")
		return err
	}

	// 容器处于关闭状态，可以修改磁盘大小
	if oldDiskLimit <= 0.0 {
		// 兼容历史容器：磁盘限制配置无效时，不做更新也不报错
		log.Warnf("Invalid or missing disk limit config, skip update: container=%v", in.ContainerId)
		return nil
	}

	// 检查底层文件系统可用空间
	imageFile := GetUpperImageFilePath(in.ContainerId)
	availableMB, err := CheckAvailableSpace(filepath.Dir(imageFile), in.ResourceLimit.DiskLimit)
	if err != nil {
		log.Errorf("Failed to check underlying filesystem space: container=%v err=%v", in.ContainerId, err)
		return err
	}
	log.Infof("Underlying filesystem available space: %.2f MB, required: %.2f MB", availableMB, in.ResourceLimit.DiskLimit)

	// 先检查数据库中是否有任务
	existingTask, err := litedb.GetDiskResizeTask(in.ContainerId)
	if err == nil && existingTask != nil {
		// 存在任务，根据任务状态处理
		switch existingTask.Status {
		case litedb.DiskResizeTaskStatusPending, litedb.DiskResizeTaskStatusRunning:
			// 有正在执行或待执行的任务，返回错误
			return fmt.Errorf("容器已有磁盘调整任务正在执行中，请等待任务完成后再修改")
		case litedb.DiskResizeTaskStatusFailed:
			// 失败的任务直接返回错误，提示人工介入
			errorMsg := existingTask.ErrorMessage
			if errorMsg == "" {
				errorMsg = "未知错误"
			}
			return fmt.Errorf("上次磁盘调整任务失败，请人工介入处理。失败原因: %s", errorMsg)
		case litedb.DiskResizeTaskStatusCompleted:
			// 已完成的任务应该已经删除，但如果存在则删除后继续
			if err := litedb.DeleteDiskResizeTask(existingTask.ID); err != nil {
				log.Warnf("Failed to delete completed task: taskID=%d err=%v", existingTask.ID, err)
			}
			// 继续执行后续逻辑
		}
	}

	// 没有任务或已清理旧任务，根据磁盘限制大小决定是同步还是异步执行
	// 从配置获取阈值，如果未配置则使用默认值 10GB
	asyncDiskResizeThresholdMB := common.Config.Agent.AsyncDiskResizeThresholdMB
	if asyncDiskResizeThresholdMB <= 0 {
		asyncDiskResizeThresholdMB = 10 * 1024.0 // 默认 10GB
	}
	cname := ""
	if inspectConfigs != nil {
		cname = strings.TrimSpace(inspectConfigs.Name)
	}
	if in.ResourceLimit.DiskLimit < asyncDiskResizeThresholdMB {
		// 同步执行：直接调整磁盘大小
		setContainerDiskResizeMaint(in.ContainerId, cname, true)
		defer setContainerDiskResizeMaint(in.ContainerId, cname, false)
		if err := UpdateContainerDiskLimit(in.ContainerId, in.ResourceLimit.DiskLimit); err != nil {
			log.Errorf("Failed to update container disk limit: container=%v err=%v", in.ContainerId, err)
			return err
		}

		// 更新数据库中的磁盘限制值
		outCfg, err := litedb.GetContainerOutConfig(in.ContainerId)
		if err == nil {
			outCfg.Config.DiskLimit = in.ResourceLimit.DiskLimit
			if err := litedb.UpdateContainerOutConfig(outCfg); err != nil {
				log.Warnf("Failed to update disk limit in database: container=%v err=%v", in.ContainerId, err)
			} else {
				log.Infof("Successfully updated disk limit in database: container=%v diskLimit=%.2fMB", in.ContainerId, in.ResourceLimit.DiskLimit)
			}
		}
	} else {
		// 异步执行：创建任务
		// 此时数据库中应该没有任务（已检查并清理）
		task := &litedb.DiskResizeTask{
			ContainerID: in.ContainerId,
			NewSizeMB:   in.ResourceLimit.DiskLimit,
			Status:      litedb.DiskResizeTaskStatusPending,
		}
		if err := litedb.CreateDiskResizeTask(task); err != nil {
			log.Errorf("Failed to create disk resize task: container=%v err=%v", in.ContainerId, err)
			return fmt.Errorf("创建磁盘调整任务失败: %v", err)
		}

		log.Infof("Created disk resize task (async execution): container=%v newSize=%.2fMB", in.ContainerId, in.ResourceLimit.DiskLimit)
		// 注意：这里不更新数据库中的 DiskLimit，等任务完成后再更新
	}

	return nil
}

func (s *ContainerServer) setSecurityConfig(nodeid int64, id, uuid, name string, pid int, fromUpdate bool, sec *pb.SecurityConfig, oldsec *pb.SecurityConfig) error {
	if sec == nil {
		return nil
	}

	if fromUpdate {
		if err := kysec.CleanAll(id, false); err != nil {
			log.Warnf("kysec.CleanAll: %v", err)
			return rpc.ErrContainerFileProtection
		}
	}

	if sec.FileProtection != nil {
		if err := kysec.UpdateFileAccess(id, sec.FileProtection.IsOn, sec.FileProtection.FileList, []string{}); err != nil {
			log.Warnf("UpdateFileAccess %v err: %v", id, err)
			return rpc.ErrContainerFileProtection
		}
	}

	if sec.ProcProtection != nil {
		hashes, err := buildProcProtectionHashes(id, sec.ProcProtection.ExeList, true)
		if err != nil {
			return rpc.ErrContainerProcProtection
		}

		if err := kysec.UpdateWhiteList(id, sec.ProcProtection.IsOn, hashes, []string{}); err != nil {
			log.Warnf("UpdateWhiteList %v err: %v", id, err)
			return rpc.ErrContainerProcProtection
		}
	}

	// 镜像签名 metadata 中携带的关键二进制 hash（path -> md5 hex），用于下发 NLMSG_FUNC_TYPE_PL
	if len(sec.ImageBinaryHashes) > 0 {
		entries := make([]kysec.ProcListEntry, 0, len(sec.ImageBinaryHashes))
		for p, h := range sec.ImageBinaryHashes {
			p = strings.TrimSpace(p)
			h = strings.TrimSpace(h)
			if p == "" || h == "" {
				continue
			}
			entries = append(entries, kysec.ProcListEntry{Path: p, HashHex: h})
		}
		if len(entries) > 0 {
			// clear=true：确保更新时内核侧状态与当前配置一致
			if err := kysec.UpdateProcList(id, true, entries, nil, true); err != nil {
				log.Warnf("UpdateProcList %v err: %v", id, err)
				// 不影响容器创建主流程：仅记录日志
			}
		}
	}

	// 网络进程白名单，通过内核实现
	if sec.NprocProtection != nil {
		IsOn := sec.NprocProtection.IsOn
		if err := kysec.UpdateNprocProtection(id, IsOn, sec.NprocProtection.ExeList, []string{}); err != nil {
			log.Warnf("UpdateNprocProtection %v err: %v", id, err)
		}
	}

	// 支持安全分级模板
	if sec.SecurityLevelTemplate < 1 || sec.SecurityLevelTemplate > 5 {
		// 默认设置为 5 级模板
		sec.SecurityLevelTemplate = 5
	}

	// 网络进程白名单比较独立，各个级别的模板都可以设置
	if err := s.SetNprocProtection(id, uuid, sec.NprocProtection); err != nil {
		log.Warnf("SaveRule id=%v err=%v", id, err)
		// return rpc.ErrContainerNprocProtection
	}

	if sec.NetworkRule == nil {
		sec.NetworkRule = oldsec.NetworkRule
	}

	hostips, err := s.getHostIps(nodeid)
	if err != nil {
		log.Warnf("get host ips failed, %v", err)
		return rpc.ErrContainerSecurityLevel
	}

	containerips, err := s.getContainerIps(id)
	if err != nil {
		log.Warnf("get container ips failed, %v", err)
		return rpc.ErrContainerSecurityLevel
	}

	// 0:白名单 1:黑名单 2:黑白名单，白名单优先级高
	listType := 0
	var downloadRules []*litedb.NetworkRule

	switch sec.SecurityLevelTemplate {
	case 5:
		// 5 级模板策略，全部可访问，配置了白名单，就按照白名单的规则走，无需处理
		downloadRules = sec.NetworkRule.Rules
	case 4:
		// 4 级模板策略，全部不可访问，除非在白名单中，等效于强制开启白名单
		sec.NetworkRule.IsOn = true
		sec.DisableCmdOperation = true
		downloadRules = sec.NetworkRule.Rules
	case 3:
		// 三级模板策略，能访问平台，平台外的通过白名单也可以访问，等效于强制开启白名单，且平台IP都在白名单内
		sec.DisableCmdOperation = true
		downloadRules = sec.NetworkRule.Rules
		fallthrough
	case 2:
		// 三级模板策略网络规则等同于二级模板，只是少了启停控制
		sec.NetworkRule.IsOn = true
		for _, ip := range hostips {
			rule := &litedb.NetworkRule{
				Protocols: []string{"tcp", "udp", "icmp"},
				Addr:      ip,
				Port:      0,
				Drop:      false,
			}
			if !containsRule(sec.NetworkRule.Rules, rule) {
				downloadRules = append(downloadRules, rule)
			}
		}
		downloadRules = append(downloadRules, sec.NetworkRule.Rules...)
	case 1:
		sec.NetworkRule.IsOn = true
		var platformrules []*litedb.NetworkRule

		if sec.NetworkAccessControll {
			for _, ip := range append(hostips, containerips...) {
				rule := &litedb.NetworkRule{
					Protocols: []string{"tcp", "udp", "icmp"},
					Addr:      ip,
					Port:      0,
					Drop:      false,
				}
				platformrules = append(platformrules, rule)
			}
			// 白名单打开，对外访问控制打开情况下，只有在白名单内的平台和容器IP可以访问
			downloadRules, err = UnionNetworkRules(platformrules, sec.NetworkRule.Rules)
			if err != nil {
				log.Warnf("UnionNetworkRules failed, %v", err)
				return rpc.ErrContainerSecurityLevel
			}

		} else {
			// 白名单打开，对外访问控制关闭情况下，平台和容器IP且不在白名单内，禁止，加黑名单，其它流量，允许
			// 换种方式实现，同时加白名单和黑名单，白名单的优先级高
			for _, ip := range append(hostips, containerips...) {
				rule := &litedb.NetworkRule{
					Protocols: []string{"tcp", "udp", "icmp"},
					Addr:      ip,
					Port:      0,
					Drop:      true,
				}
				platformrules = append(platformrules, rule)
			}

			downloadRules = append(sec.NetworkRule.Rules, platformrules...)
			listType = 2
		}
	default:
		log.Warnf("invalid parameter SecurityLevelTemplate: %v", sec.SecurityLevelTemplate)
		return rpc.ErrContainerSecurityLevel
	}

	if err := s.SetNetworkRule(id, name, pid, sec.NetworkRule.IsOn, listType, downloadRules); err != nil {
		log.Warnf("UpdateContainerIPtablesFile %v err: %v", name, err)
		return rpc.ErrContainerNetworkRule
	}

	// 启停控制比较独立，各个级别的模板设置方式都一样
	if err := authz.HandleSensitiveContainer(sec.DisableCmdOperation, fromUpdate, name, id); err != nil {
		log.Warnf("HandleSensitiveContainer err=%v", err)
		return rpc.ErrContainerCmdOperation
	}

	return nil
}

// ResumeContainerProcProtection 在程序重启后恢复容器进程保护配置，与 setSecurityConfig 中 ProcProtection 逻辑一致：
// 使用 ExeList 与 defaultShellPaths 中不在 ExeList 的路径计算 hash 后写入白名单，供 resumeContainerConfigs 调用。
func ResumeContainerProcProtection(containerID string, pp *secpb.ProcProtection) error {
	if pp == nil {
		return nil
	}
	hashes, _ := buildProcProtectionHashes(containerID, pp.ExeList, false)
	return kysec.UpdateWhiteList(containerID, pp.IsOn, hashes, []string{})
}

func (s *ContainerServer) SetNetworkRule(id, name string, pid int, on bool, blacklist int, rules []*litedb.NetworkRule) error {
	fileName := id + "-" + name
	if err := iptables.UpdateContainerIPtablesFile(fileName, pid, on, blacklist, rules); err != nil {
		return rpc.ErrContainerNetworkRule
	}

	return nil
}

func (s *ContainerServer) SetNprocProtection(id, uuid string, cfg *secpb.ProcProtection) error {
	if cfg == nil {
		return nil
	}

	inRule := &litedb.ProcProtection{
		IsOn:    cfg.IsOn,
		ExeList: cfg.ExeList,
	}

	if err := opensnitch.SaveRule(inRule, id, uuid); err != nil {
		return rpc.ErrContainerNprocProtection
	}

	return nil
}

func (s *ContainerServer) create(nodeid int64, configs *pb.ContainerConfigs, netlog *db.RuntimeLog) (string, error) {
	if configs == nil || configs.Image == "" {
		return "", rpc.ErrInvalidArgument
	} else if !regexp.MustCompile(containerNamePattern).MatchString(configs.Name) {
		return "", status.Errorf(codes.InvalidArgument, "容器名参数错误")
	}

	cli, err := docker.Client()
	if err != nil {
		return "", rpc.ErrInternal
	}

	if err := ensureImage(configs.Image); err != nil {
		return "", status.Errorf(codes.Internal, "检查镜像信息失败")
	}

	labels := map[string]string{
		"KS_SCMC_DESC": configs.Desc,
		"KS_SCMC_UUID": configs.Uuid,
	}
	// 写入磁盘限制到 label，List 时用此值显示 limit，否则会误用 Docker SizeRootFs（根文件系统总大小）作为 limit
	if configs.ResourceLimit != nil && configs.ResourceLimit.DiskLimit > 0 {
		labels["KS_SCMC_DISK_LIMIT"] = fmt.Sprintf("%f", configs.ResourceLimit.DiskLimit)
	} else {
		labels["KS_SCMC_DISK_LIMIT"] = fmt.Sprintf("%f", defaultDiskLimitMB)
	}

	config := container.Config{
		Image:       configs.Image,
		Labels:      labels,
		Env:         createContainerEnvs(configs.Envs, configs.Uuid),
		AttachStdin: true, // AttachStdin, Tty: make sure container like OS(ubuntu, centos) will not exit after start
		Tty:         true,
	}

	if configs.Cmd != "" {
		var cmdSlice strslice.StrSlice = strings.Fields(configs.Cmd)
		config.Cmd = cmdSlice
	} else {
		var cmdSlice strslice.StrSlice = strings.Fields("/bin/bash")
		config.Cmd = cmdSlice
	}

	/* 设置容器主机名称 */
	if configs.Hostname != "" {
		config.Hostname = configs.Hostname
	} else {
		/* 默认容器hostname和容器名一致 */
		config.Hostname = configs.Name
	}

	// 因为容器内需要使用GPU，这里需要设置为 true.
	hostConfig := container.HostConfig{
		Privileged: true, // force non-privileged
	}

	// 设置 IPC 信息
	if configs.Ipcname != "" {
		modeName := "container:ipc." + configs.Ipcname
		hostConfig.IpcMode = container.IpcMode(modeName)
	}

	for _, m := range configs.Mounts {
		hostConfig.Mounts = append(hostConfig.Mounts, mount.Mount{
			Type:     mount.Type(m.Type),
			Source:   m.Source,
			Target:   m.Target,
			ReadOnly: m.ReadOnly,
		})
	}

	// 额外挂载磁盘（需要在 ContainerCreate 前准备好 host source 目录）
	// 磁盘镜像以 configs.Uuid 作为目录隔离，避免依赖 containerID（此时尚未生成）。
	for _, d := range configs.Disks {
		if d == nil {
			continue
		}
		mp, err := EnsureExtraDiskMounted(configs.Uuid, d.Name, d.SizeMb)
		if err != nil {
			return "", status.Errorf(codes.Internal, "创建磁盘失败: %v", err)
		}
		hostConfig.Mounts = append(hostConfig.Mounts, mount.Mount{
			Type:   mount.Type("bind"),
			Source: mp,
			Target: d.MountPoint,
		})
	}

	// configs.EnableGraphic 默认开启，后面应用里有图形化选项
	if err := containerGraphicSetup(configs.Name, &config, &hostConfig); err != nil {
		log.Infof("containerGraphicSetup err=%v", err)
		return "", rpc.ErrInternal
	}

	if configs.RestartPolicy != nil {
		hostConfig.RestartPolicy.Name = configs.RestartPolicy.Name
		hostConfig.RestartPolicy.MaximumRetryCount = int(configs.RestartPolicy.MaxRetry)
	}

	if configs.ResourceLimit != nil {
		hostConfig.Resources = dockerResourceConfig(configs.ResourceLimit)
	}

	networkConfig := &network.NetworkingConfig{
		EndpointsConfig: make(map[string]*network.EndpointSettings, len(configs.Networks)),
	}

	var loginfo []string

	for _, v := range configs.Networks {
		if err := checkNetworkInfo(v.Interface, "", &v.IpAddress, int(v.IpPrefixLen)); err != nil {
			return "", err
		}

		networkConfig.EndpointsConfig[v.Interface] = &network.EndpointSettings{
			IPAMConfig: &network.EndpointIPAMConfig{
				IPv4Address: v.IpAddress,
			},
			IPAddress:   v.IpAddress,
			IPPrefixLen: int(v.IpPrefixLen),
			MacAddress:  v.MacAddress,
			Gateway:     v.Gateway,
		}

		if v.IpAddress != "" {
			loginfo = append(loginfo, fmt.Sprintf("%s", v.IpAddress))
		}
	}

	if netlog != nil && len(loginfo) != 0 {
		netlog.Detail = "创建网络: [" + strings.Join(loginfo, ",") + "]"
	}

	var networkConfigCreate *network.NetworkingConfig
	if len(configs.Networks) > 0 {
		ifs := configs.Networks[0].Interface
		networkConfigCreate = &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{
				ifs: networkConfig.EndpointsConfig[ifs],
			},
		}
	}

	body, err := cli.ContainerCreate(context.Background(), &config, &hostConfig, networkConfigCreate, nil, configs.Name)
	if err != nil {
		log.Warnf("ContainerCreate: %v", err)
		return "", transDockerError(err)
	}

	if len(configs.Networks) > 1 {
		for i := 1; i < len(configs.Networks); i++ {
			ifs := configs.Networks[i].Interface
			network := networkConfig.EndpointsConfig[ifs]
			err = cli.NetworkConnect(context.Background(), ifs, body.ID, network)
			if err != nil {
				log.Warnf("NetworkConnect: %v", err)
			}
		}
	}

	if err := s.setSecurityConfig(nodeid, body.ID, configs.Uuid, configs.Name, 0,
		false, configs.SecurityConfig, nil); err != nil {
		log.Warnf("setSecurityConfig failed err=%v", err)
		if e := s.remove(cli, body.ID, true, true); e != nil {
			log.Warnf("after setSecurityConfig failed remove container=%v err=%v", body.ID, e)
			return body.ID, err
		}
		return "", err
	}

	// 如果设置了磁盘限制，或需要使用默认磁盘限制，则创建并挂载 loop device。
	// 注意：setDiskLimit 会在需要时把默认值写回 configs.ResourceLimit.DiskLimit，
	// 这样配置会保存到数据库，前端 Inspect 时能拿到最终生效的值。
	if err := s.setDiskLimit(nodeid, body.ID, configs.ResourceLimit); err != nil {
		log.Warnf("SetDiskLimit failed err=%v", err)
		if err := s.remove(cli, body.ID, true, true); err != nil {
			log.Warnf("After setDiskLimit failed remove container=%v err=%v", body.ID, err)
			return body.ID, err
		}
		return "", err
	}

	return body.ID, nil
}

// 要从 controller 传递过来才有
func getUIDFromCtx(ctx context.Context) int64 {
	var uid int64
	md, ok := metadata.FromIncomingContext(ctx)
	if ok {
		values := md["user_id"]
		if len(values) > 0 {
			id, err := strconv.ParseInt(values[0], 10, 64)
			if err == nil {
				uid = id
			}
		}
	}
	return uid
}

func initRuntimeLog(netlog *db.RuntimeLog, ctx context.Context, NodeId int64, ContainerName string, eventType int64) {
	netlog.UserID = getUIDFromCtx(ctx)
	netlog.NodeId = NodeId
	netlog.EventType = eventType
	netlog.EventModule = int64(logging.EVENT_MODULE_CONTAINER)
	if ContainerName != "" {
		netlog.Target = fmt.Sprintf("%v", ContainerName)
	}
}

func (s *ContainerServer) Create(ctx context.Context, in *pb.CreateRequest) (*pb.CreateReply, error) {
	if in.Configs == nil {
		return nil, rpc.ErrInvalidArgument
	}

	var netlog db.RuntimeLog
	initRuntimeLog(&netlog, ctx, in.NodeId, in.Configs.Name, int64(logging.EVENT_TYPE_CREATE_CONTAINER))

	// in.Configs.Ipcname = "testipc"
	uuid := uuid.New().String()
	cfgs := litedb.ContainerConfig{
		UUID:           uuid,
		ContainerName:  in.Configs.Name,
		SecurityConfig: in.Configs.SecurityConfig,
	}

	if err := litedb.CreateContainerConfig(&cfgs); err != nil {
		return nil, rpc.ErrInternal
	}

	in.Configs.Uuid = uuid
	id, err := s.create(in.NodeId, in.Configs, &netlog)

	// 通过 ipcname 获取 ipc容器的容器 id
	ipcID := ""
	if in.Configs.Ipcname != "" {
		ipcInfo, err := litedb.GetIpcConfigByName(in.Configs.Ipcname)
		if err != nil {
			log.Warnf("GetIpcConfigByName name: %v, err: %v", in.Configs.Ipcname, err)
		} else {
			ipcID = ipcInfo.ContainerID
		}
	}

	if err != nil {
		litedb.RemoveContainerConfigByID(cfgs.ID)
	} else {
		cfgs.ContainerID = id
		litedb.UpdateContainerConfig(&cfgs)

		// 容器磁盘限制相关数据
		var w, r int64 = int64(0), int64(0)
		diskLimit := 5 * 1024.0
		if in.Configs.ResourceLimit != nil {
			w = in.Configs.ResourceLimit.DiskWbw
			r = in.Configs.ResourceLimit.DiskRbw
			diskLimit = in.Configs.ResourceLimit.DiskLimit
		}

		outCfg, err := litedb.GetContainerOutConfigByName(in.Configs.Name)
		if err != nil {
			if err == db.ErrRecordNotFound {
				outCfg = &litedb.ContainerOutConfig{
					ContainerID:   id,
					ContainerName: in.Configs.Name,
					Config: litedb.KyConfig{
						DiskRbw:   r,
						DiskWbw:   w,
						DiskLimit: diskLimit,
						IpcName:   in.Configs.Ipcname,
						IpcID:     ipcID,
						Disks:     toOutDiskConfigs(in.Configs.Disks),
						AppRun:    in.Configs.GetMiscConfig().GetAppRun(),
					},
				}
				litedb.CreateContainerOutConfig(outCfg)
				go s.appEntrySync(outCfg.Config.AppRun, in.Configs.Name)
			}
		} else {
			outCfg.ContainerID = id
			outCfg.Config.DiskWbw = w
			outCfg.Config.DiskRbw = r
			outCfg.Config.DiskLimit = diskLimit
			outCfg.Config.IpcName = in.Configs.Ipcname
			outCfg.Config.IpcID = ipcID
			outCfg.Config.Disks = toOutDiskConfigs(in.Configs.Disks)
			litedb.UpdateContainerOutConfig(outCfg)
		}

		if len(in.Configs.Disks) > 0 {
			if err := applyExtraDiskBlkioLimits(id, uuid, in.Configs.Disks, nil); err != nil {
				log.Warnf("applyExtraDiskBlkioLimits at create container=%s err=%v", id, err)
			}
		}
	}

	if err == nil && netlog.Detail != "" {
		runtimeLogChan <- &netlog
	}

	// 网络限速配置
	litedb.DelNetworkLimit(id)
	for _, ifs := range in.Configs.Networks {
		data := &litedb.NetworkLimit{
			ContainerID:         id,
			DockerInterfaceName: ifs.Interface,
			NetWbw:              ifs.NetWbw,
			NetRbw:              ifs.NetRbw,
		}
		litedb.CreateNetworkLimit(data)
	}

	return &pb.CreateReply{ContainerId: id}, err
}

// 判断容器里面文件是否存在
func (s *ContainerServer) CheckFileInContainer(containerID, filePath string) bool {
	cli, err := docker.Client()
	if err != nil {
		log.Warnf("CheckFileInContainer client err: %v", err)
		return false
	}

	f, stat, err := cli.CopyFromContainer(context.Background(), containerID, filePath)
	if err != nil {
		log.Warnf("CopyFromContainer container=%v path=%v, err=%v", containerID, filePath, err)
		return false
	}
	defer f.Close()

	if stat.Mode.IsDir() {
		log.Warnf("%v is directory", filePath)
		return false
	}
	return true
}

type DesktopSession struct {
	Username string
	UID      string
	Display  string
	Active   bool
}

// 获取当前的会话和用户名
// SESSION UID USER SEAT TTY
func GetActiveDesktopSessions() ([]DesktopSession, error) {
	var sessions []DesktopSession
	cmd := exec.Command("loginctl", "list-sessions", "--no-legend")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("loginctl failed: %v", err)
	}

	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		sessionID := fields[0]
		username := fields[2]
		userID := fields[1]
		sessionType := fields[3]
		isGraphical := strings.Contains(sessionType, "tty") ||
			strings.Contains(sessionType, "seat") ||
			strings.Contains(sessionType, "x11") ||
			strings.Contains(sessionType, "wayland")
		if !isGraphical {
			continue
		}

		session, err := getSessionDetails(sessionID, username, userID)
		if err == nil && session.Active {
			sessions = append(sessions, session)
		}
	}
	return sessions, nil
}

func getSessionDetails(sessionID, username, userID string) (DesktopSession, error) {
	session := DesktopSession{Username: username, UID: userID}
	cmd := exec.Command("loginctl", "show-session", sessionID,
		"-p", "Display", "-p", "Active")
	output, err := cmd.Output()
	if err == nil {
		lines := strings.Split(strings.TrimSpace(string(output)), "\n")
		for _, line := range lines {
			parts := strings.Split(line, "=")
			if len(parts) != 2 {
				continue
			}

			if strings.HasPrefix(parts[0], "Display") {
				session.Display = parts[1]
			} else if parts[1] == "yes" {
				session.Active = true
			}
		}
	}

	if session.Display == "" {
		session.Display = ":0"
	}

	return session, nil
}

// 获取xauth list 的数据
// 3.4 默认在: /run/lightdm/{username}/xauthority
func (s *ContainerServer) getXauthCert(display, username string) (xauthList string, err error) {
	if username == "" {
		return "", fmt.Errorf("用户名不能为空")
	}

	authFile := filepath.Join("/run/lightdm", username, "xauthority")
	if _, err := os.Stat(authFile); err != nil {
		return "", fmt.Errorf("xauthority文件不存在: %s, 错误: %v", authFile, err)
	}

	cmdArgs := []string{
		"-f",
		authFile,
		"list",
		display,
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd := exec.Command("xauth", cmdArgs...)
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	cmd.Stdin = os.Stdin

	if err := cmd.Run(); err != nil {
		log.Warnf("Run %+v err: %v", cmd, err)
		return "", fmt.Errorf("执行xauth命令失败: %v, 错误输出: %s", err, stderrBuf.String())
	}

	// 返回捕获的xauth list内容
	xauthList = stdoutBuf.String()
	return xauthList, nil
}

// 设置容器的Xauth 信息
func (s *ContainerServer) setContainerXauthInfo(display, username, containerID, containerName string) (path string, err error) {
	xauthkey, err := s.getXauthCert(display, username)
	if err != nil {
		return "", err
	}

	cli, err := docker.Client()
	if err != nil {
		return "", fmt.Errorf("Docker Clien err: %v", err)
	}

	info, err := cli.ContainerInspect(context.Background(), containerID)
	if err != nil {
		return "", fmt.Errorf("ContainerInspect err: %v", err)
	}

	hostname := ""
	if info.Config != nil {
		hostname = info.Config.Hostname
	}
	if hostname == "" {
		return "", fmt.Errorf("Get %s hostname err!", containerID)
	}

	containerKey := ""
	lines := strings.Split(xauthkey, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		parts := strings.SplitN(line, "/", 2)
		if len(parts) != 2 {
			continue
		}

		containerKey = fmt.Sprintf("%s/%s", hostname, parts[1])
		break
	}

	keys := strings.Fields(containerKey)
	if len(keys) != 3 {
		return "", fmt.Errorf("Get xauth key error!")
	}

	displayNum := display[1:]
	xauthFilePath := filepath.Join("/tmp", ".xauth", containerName, displayNum)
	if err := os.MkdirAll(xauthFilePath, 0o755); err != nil {
		return "", err
	}
	xauthFilePath = filepath.Join(xauthFilePath, "Xauthority")
	ioutil.WriteFile(xauthFilePath, []byte{}, 0o600)

	cmdArgs := []string{
		"-f", xauthFilePath,
		"add",
		keys[0],
		keys[1],
		keys[2],
	}

	log.Warnf("xauthFilePath = %s", xauthFilePath)

	cmd := exec.Command("sudo", append([]string{"xauth"}, cmdArgs...)...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("DISPLAY=%s", display))
	if output, err := cmd.Output(); err != nil {
		log.Warnf("Run xauth err: %v, cmd: %v, output=%q", err, cmd, string(output))
		return "", err
	}

	return xauthFilePath, nil
}

// 这里只能是容器名，不能是容器ID
// do.sh 不存在，就判断app.sh 是否存在
func (s *ContainerServer) ExecSSHAccessContainerGUI(containerID, containerName, scriptPath string) {
	if !s.CheckFileInContainer(containerID, scriptPath) {
		log.Warnf("container: %s, File: %s not exist!", containerName, scriptPath)
		return
	}

	display := ":0"
	username := ""
	sessions, err := GetActiveDesktopSessions()
	if err == nil && len(sessions) > 0 {
		for _, session := range sessions {
			if session.Active {
				display = session.Display
				username = session.Username
				break
			}
		}
	}

	env := fmt.Sprintf("-e DISPLAY=%s", display)
	xauthpath, err := s.setContainerXauthInfo(display, username, containerID, containerName)
	if err != nil {
		log.Warnf("setContainerXauthInfo err: %v", err)
		xauthpath = ""
	} else {
		env = fmt.Sprintf("%s -e XAUTHORITY=%s", env, xauthpath)
	}

	if xauthpath == "" {
		xauthpath = "/tmp/.xauth/Xauthority"
	}

	cmdArgs := []string{
		"exec",
		"-e", fmt.Sprintf("DISPLAY=%s", display),
		"-e", fmt.Sprintf("XAUTHORITY=%s", xauthpath),
		containerName,
		scriptPath,
	}

	customEnv := []string{
		fmt.Sprintf("DISPLAY=%s", display),
	}
	cmd := exec.Command("sudo", append([]string{"docker"}, cmdArgs...)...)
	cmd.Env = append(os.Environ(), customEnv...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	if err := cmd.Run(); err != nil {
		log.Warnf("Run %+v err: %v", cmd, err)
	}

	return
}

func (s *ContainerServer) Start(ctx context.Context, in *pb.StartRequest) (*pb.StartReply, error) {
	if (len(in.Ids)) <= 0 || len(in.Ids[0].ContainerIds) <= 0 {
		return nil, rpc.ErrInvalidArgument
	}

	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	var (
		reply pb.StartReply
		opts  types.ContainerStartOptions
	)

	for _, id := range in.Ids[0].ContainerIds {
		// 检查是否有磁盘调整任务
		task, err := litedb.GetDiskResizeTask(id)
		if err == nil && task != nil {
			var failReason string
			switch task.Status {
			case litedb.DiskResizeTaskStatusPending, litedb.DiskResizeTaskStatusRunning:
				// 有正在执行或待执行的任务，提示等待
				failReason = "后台正在更改磁盘大小限制，请稍后"
			case litedb.DiskResizeTaskStatusFailed:
				// 失败的任务，提示人工介入并给出失败原因
				errorMsg := task.ErrorMessage
				if errorMsg == "" {
					errorMsg = "未知错误"
				}
				failReason = fmt.Sprintf("上次磁盘调整任务失败，请人工介入处理。失败原因: %s", errorMsg)
			case litedb.DiskResizeTaskStatusCompleted:
				// 已完成的任务不影响启动，但应该已经被删除了
				// 如果还存在，删除它
				_ = litedb.DeleteDiskResizeTask(task.ID)
			}
			if failReason != "" {
				log.Warnf("Container start blocked: container=%v reason=%s", id, failReason)
				reply.FailInfos = append(reply.FailInfos, &pb.ContainerFailInfo{
					ContainerId: id,
					FailReason:  failReason,
				})
				continue
			}
		}

		// Ensure disk limit mount before start (fixes un-mounted loop device after host reboot)
		if err := EnsureDiskLimitMounted(id); err != nil {
			log.Warnf("EnsureDiskLimitMounted before start: container=%v err=%v", id, err)
			reply.FailInfos = append(reply.FailInfos, &pb.ContainerFailInfo{
				ContainerId: id,
				FailReason:  fmt.Sprintf("恢复磁盘限制挂载失败: %v", err),
			})
			continue
		}

		// Ensure extra data disk images mounted (bind source is *.mnt; after reboot loop may be detached)
		if inf, errInsp := cli.ContainerInspect(context.Background(), id); errInsp == nil && inf.Config != nil {
			uuid := strings.TrimSpace(inf.Config.Labels["KS_SCMC_UUID"])
			if uuid != "" {
				if err := EnsureExtraDiskImagesMountedForUUID(uuid); err != nil {
					log.Warnf("EnsureExtraDiskImagesMountedForUUID before start: container=%v uuid=%s err=%v", id, uuid, err)
					reply.FailInfos = append(reply.FailInfos, &pb.ContainerFailInfo{
						ContainerId: id,
						FailReason:  fmt.Sprintf("恢复额外数据盘挂载失败: %v", err),
					})
					continue
				}
			}
		}

		if err := cli.ContainerStart(context.Background(), id, opts); err != nil {
			log.Warnf("ContainerStart: id=%v %v", id, err)
			var failReason string

			/*
				if strings.HasSuffix(err.Error(), "Address already in use") {
					faileReason = "IP已被占用"
				} else if s, _ := status.FromError(err); s != nil {
					faileReason = s.Message()
				}
			*/

			if strings.HasSuffix(err.Error(), "Address already in use") {
				failReason = "IP已被占用"
			}

			if failReason == "" && strings.Contains(err.Error(), "network") && strings.HasSuffix(err.Error(), "not found") {
				failReason = "网卡不存在"
			}

			if failReason == "" {
				failReason = "启动命令错误"
			}

			reply.FailInfos = append(reply.FailInfos, &pb.ContainerFailInfo{
				ContainerId: id,
				FailReason:  failReason,
			})
			continue
		}

		reply.OkIds = append(reply.OkIds, id)
	}

	if len(reply.OkIds) > 0 {
		// 容器启动成功，要通知所有容器更新 iptables 规则
		file, err := os.OpenFile(updateContainerFlagFile, os.O_RDONLY|os.O_CREATE, 0o644)
		if err != nil {
			log.Warnf("create flag failed when start contain: %v", updateContainerFlagFile)
		}
		defer file.Close()
	}

	return &reply, nil
}

func (s *ContainerServer) parallelProcessing(operate string, contaienrIds []string) ([]string, []*pb.ContainerFailInfo, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, nil, rpc.ErrInternal
	}

	var (
		timeout   = time.Second
		wg        sync.WaitGroup
		lock      sync.Mutex
		okIDs     []string
		failInfos []*pb.ContainerFailInfo
	)

	for _, id := range contaienrIds {
		wg.Add(1)
		go func(containerID string) {
			defer wg.Done()
			var err error
			if operate == "ContainerStop" {
				err = cli.ContainerStop(context.Background(), containerID, &timeout)
			} else if operate == "ContainerRestart" {
				err = cli.ContainerRestart(context.Background(), containerID, &timeout)
			} else {
				log.Warnf("%v: id=%v ", operate, containerID)
				return
			}

			if err != nil {
				log.Warnf("%v: id=%v %v", operate, containerID, err)
				var faileReason string
				if s, _ := status.FromError(err); s != nil {
					faileReason = s.Message()
				}
				lock.Lock()
				failInfos = append(failInfos, &pb.ContainerFailInfo{
					ContainerId: containerID,
					FailReason:  faileReason,
				})
				lock.Unlock()
				return
			}
			okIDs = append(okIDs, containerID)
		}(id)
	}

	wg.Wait()
	return okIDs, failInfos, nil
}

func (s *ContainerServer) Stop(ctx context.Context, in *pb.StopRequest) (*pb.StopReply, error) {
	if (len(in.Ids)) <= 0 || len(in.Ids[0].ContainerIds) <= 0 {
		return nil, rpc.ErrInvalidArgument
	}

	okIDs, failInfos, err := s.parallelProcessing("ContainerStop", in.Ids[0].ContainerIds)
	if err != nil {
		return nil, err
	}

	if len(okIDs) > 0 {
		// 容器停止成功，要通知所有容器更新 iptables 规则
		file, err := os.OpenFile(updateContainerFlagFile, os.O_RDONLY|os.O_CREATE, 0o644)
		if err != nil {
			log.Warnf("create flag failed when stop contain: %v", updateContainerFlagFile)
		}
		defer file.Close()
	}

	return &pb.StopReply{
		OkIds:     okIDs,
		FailInfos: failInfos,
	}, nil
}

func (s *ContainerServer) Kill(ctx context.Context, in *pb.KillRequest) (*pb.KillReply, error) {
	if (len(in.Ids)) <= 0 || len(in.Ids[0].ContainerIds) <= 0 {
		return nil, rpc.ErrInvalidArgument
	}

	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	var reply pb.KillReply
	for _, id := range in.Ids[0].ContainerIds {
		if err := cli.ContainerKill(context.Background(), id, ""); err != nil {
			log.Warnf("ContainerKill: id=%v %v", id, err)
			var faileReason string
			if s, _ := status.FromError(err); s != nil {
				faileReason = s.Message()
			}
			reply.FailInfos = append(reply.FailInfos, &pb.ContainerFailInfo{
				ContainerId: id,
				FailReason:  faileReason,
			})
			continue
		}
		reply.OkIds = append(reply.OkIds, id)
	}

	return &reply, nil
}

func (s *ContainerServer) Restart(ctx context.Context, in *pb.RestartRequest) (*pb.RestartReply, error) {
	if (len(in.Ids)) <= 0 || len(in.Ids[0].ContainerIds) <= 0 {
		return nil, rpc.ErrInvalidArgument
	}

	okIDs, failInfos, err := s.parallelProcessing("ContainerRestart", in.Ids[0].ContainerIds)
	if err != nil {
		return nil, err
	}

	return &pb.RestartReply{
		OkIds:     okIDs,
		FailInfos: failInfos,
	}, nil
}

func (s *ContainerServer) disklimit(containerName string, in *pb.UpdateRequest) {
	outCfg, err := litedb.GetContainerOutConfig(in.ContainerId)
	if err != nil { // 这里不应该出错, 记录在创建容器的时候生成的
		var w, r int64 = 0, 0
		if in.ResourceLimit != nil {
			w = in.ResourceLimit.DiskWbw
			r = in.ResourceLimit.DiskRbw
		}
		outCfg = &litedb.ContainerOutConfig{
			ContainerID:   in.ContainerId,
			ContainerName: containerName,
			Config: litedb.KyConfig{
				DiskRbw: r,
				DiskWbw: w,
			},
		}
		litedb.CreateContainerOutConfig(outCfg)
		rStr := fmt.Sprintf("%d", r)
		wStr := fmt.Sprintf("%d", w)
		docker.SetContainerDiskLimit("disk_rbw", in.ContainerId, rStr)
		docker.SetContainerDiskLimit("disk_wbw", in.ContainerId, wStr)
	} else {
		chg := false
		if in.ResourceLimit != nil {
			if outCfg.Config.DiskRbw != in.ResourceLimit.DiskRbw {
				outCfg.Config.DiskRbw = in.ResourceLimit.DiskRbw
				r := in.ResourceLimit.DiskRbw
				rStr := fmt.Sprintf("%d", r)
				docker.SetContainerDiskLimit("disk_rbw", in.ContainerId, rStr)
				chg = true
			}
			if outCfg.Config.DiskWbw != in.ResourceLimit.DiskWbw {
				outCfg.Config.DiskWbw = in.ResourceLimit.DiskWbw
				w := in.ResourceLimit.DiskWbw
				wStr := fmt.Sprintf("%d", w)
				docker.SetContainerDiskLimit("disk_wbw", in.ContainerId, wStr)
				chg = true
			}
			if chg {
				litedb.UpdateContainerOutConfig(outCfg) // 更新数据库
			}
		}
	}
}

func (s *ContainerServer) compareEnvSlices(a, b []*pb.EnvVar) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i] == nil && b[i] == nil {
			continue
		}
		if a[i] == nil || b[i] == nil {
			return false
		}
		if a[i].Key != b[i].Key || a[i].Value != b[i].Value {
			return false
		}
	}

	return true
}

func (s *ContainerServer) Update(ctx context.Context, in *pb.UpdateRequest) (*pb.UpdateReply, error) {
	var reply pb.UpdateReply
	if in.ContainerId == "" || (in.ResourceLimit == nil && in.RestartPolicy == nil && in.Networks == nil && in.SecurityConfig == nil &&
		len(in.Disks) == 0 && len(in.Mounts) == 0 && len(in.Envs) == 0 && strings.TrimSpace(in.Ipcname) == "" && in.GetMiscConfig() == nil) {
		return nil, rpc.ErrInvalidArgument
	}

	cfgs, err := litedb.GetContainerConfig(in.ContainerId)
	if err != nil {
		log.Infof("GetContainerConfig err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	var netlog db.RuntimeLog
	initRuntimeLog(&netlog, ctx, in.NodeId, cfgs.ContainerName, int64(logging.EVENT_TYPE_UPDATE_CONTAINER))

	for _, v := range in.Networks {
		if err := checkNetworkInfo(v.Interface, in.ContainerId, &v.IpAddress, int(v.IpPrefixLen)); err != nil {
			return nil, err
		}
		// 支持网络限速配置
		data, err := litedb.GetNetworkLimitByNic(in.ContainerId, v.Interface)
		if err != nil { // 没有找到
			data = &litedb.NetworkLimit{
				ContainerID:         in.ContainerId,
				DockerInterfaceName: v.Interface,
				NetWbw:              v.NetWbw,
				NetRbw:              v.NetRbw,
			}
			litedb.CreateNetworkLimit(data)
		} else {
			if (data.NetWbw != v.NetWbw) || (data.NetRbw != v.NetRbw) {
				data.NetWbw = v.NetWbw
				data.NetRbw = v.NetRbw
				litedb.UpdateNetworkLimit(data)
				s.ContainerTCConfig(in.ContainerId, v.Interface)
			}
		}
	}

	inspectConfigs, pid, err := s.inspect(in.ContainerId, false)
	if err != nil {
		log.Warnf("inspect container=%v err=%v", in.ContainerId, err)
		return nil, rpc.ErrInternal
	}

	effectiveDisks := in.Disks
	if len(effectiveDisks) == 0 {
		effectiveDisks = inspectConfigs.Disks
	}
	// 仅名称/挂载点/容量变更要求离线；读写限速可在运行中生效（与根分区一致）
	diskLayoutChanged := !disksStructureEqual(inspectConfigs.Disks, effectiveDisks)
	if diskLayoutChanged && !isOfflineStatus(inspectConfigs.Status) {
		return nil, status.Errorf(codes.FailedPrecondition, "容器处于在线状态，无法创建或修改磁盘")
	}

	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	resForUpdate := in.ResourceLimit
	if resForUpdate == nil {
		resForUpdate = inspectConfigs.ResourceLimit
	}
	config := container.UpdateConfig{
		Resources: dockerResourceConfig(resForUpdate),
	}

	if in.RestartPolicy != nil {
		config.RestartPolicy = container.RestartPolicy{
			Name:              in.RestartPolicy.Name,
			MaximumRetryCount: int(in.RestartPolicy.MaxRetry),
		}
	}

	body, err := cli.ContainerUpdate(context.Background(), in.ContainerId, config)
	if err != nil {
		log.Warnf("ContainerUpdate: %v", err)
		return nil, transDockerError(err)
	}

	if len(body.Warnings) > 0 {
		log.Infof("ContainerUpdate result warnings: %v", body.Warnings)
	}

	s.updateNetwork(ctx, cli, in.ContainerId, in.Networks, &netlog)

	// 若容器已有镜像携带的 binary_hashes，而本次更新请求未携带该字段，则进行继承，避免后续安全配置更新丢失 binary_hashes。
	if cfgs.SecurityConfig != nil && len(cfgs.SecurityConfig.ImageBinaryHashes) > 0 {
		if in.SecurityConfig == nil || len(in.SecurityConfig.ImageBinaryHashes) == 0 {
			if in.SecurityConfig == nil {
				in.SecurityConfig = &pb.SecurityConfig{}
			}
			if in.SecurityConfig.ImageBinaryHashes == nil {
				in.SecurityConfig.ImageBinaryHashes = make(map[string]string, len(cfgs.SecurityConfig.ImageBinaryHashes))
			}
			for k, v := range cfgs.SecurityConfig.ImageBinaryHashes {
				// 只在调用方未显式覆盖该 key 时继承
				if _, exists := in.SecurityConfig.ImageBinaryHashes[k]; !exists {
					in.SecurityConfig.ImageBinaryHashes[k] = v
				}
			}
		}
	}

	if err := s.setSecurityConfig(in.NodeId, in.ContainerId, inspectConfigs.Uuid,
		inspectConfigs.Name, pid, true, in.SecurityConfig, cfgs.SecurityConfig); err != nil {
		log.Warnf("Update setSecurityConfig err=%v", err)
		return nil, err
	}

	cfgs.SecurityConfig = in.SecurityConfig
	if err := litedb.UpdateContainerConfig(cfgs); err != nil {
		log.Infof("UpdateContainerConfig err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	var change int
	var envs []string

	if !s.compareEnvSlices(inspectConfigs.Envs, in.Envs) {
		change |= docker.EnvBit
		for _, env := range in.Envs {
			if env == nil {
				continue
			}
			k := env.Key
			v := env.Value
			envs = append(envs, k+"="+v)
			// 磁盘读写速度、磁盘读写频率
			if k == "disk_wio" || k == "disk_rio" || k == "disk_rbw" || k == "disk_wbw" {
				if err := docker.SetContainerDiskLimit(k, in.ContainerId, v); err != nil {
					return nil, err
				}
			}
		}
		log.Debugf("%v envs change, in.Envs: %+v, generated envs: %+v", inspectConfigs.ContainerId, in.Envs, envs)
	}

	/*
		if !reflect.DeepEqual(inspectConfigs.Envs, in.Envs) {
			change |= docker.EnvBit
			for k, v := range in.Envs {
				envs = append(envs, k+"="+v)
				// 磁盘读写速度、磁盘读写频率
				if k == "disk_wio" || k == "disk_rio" || k == "disk_rbw" || k == "disk_wbw" {
					if err := docker.SetContainerDiskLimit(k, in.ContainerId, v); err != nil {
						return nil, err
					}
				}
			}
			log.Debugf("%v envs change, %+v, %+v", inspectConfigs.ContainerId, in.Envs, envs)
		}
	*/

	// 额外数据盘容量变更：与根盘相同走 loop+ext4 扩容/缩容（须已离线，见 diskLayoutChanged 校验）
	if len(effectiveDisks) > 0 {
		if err := doExtraDiskCapacityResizes(in.ContainerId, cfgs.ContainerName, inspectConfigs.Uuid, inspectConfigs.Disks, effectiveDisks); err != nil {
			return nil, status.Errorf(codes.Internal, "调整额外磁盘大小失败: %v", err)
		}
	}

	// 共享目录 mounts 与 额外挂载磁盘 disks 需要合并后再对比，否则会误删磁盘挂载
	mergedMounts := make([]*pb.Mount, 0, len(in.Mounts)+len(effectiveDisks))
	mergedMounts = append(mergedMounts, in.Mounts...)
	diskMounts, err := mountsFromDisks(inspectConfigs.Uuid, effectiveDisks)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "准备磁盘挂载失败: %v", err)
	}
	mergedMounts = append(mergedMounts, diskMounts...)

	mountMap, equal := docker.CompareMounts(inspectConfigs.Mounts, mergedMounts)
	if !equal {
		change |= docker.MountBit
		log.Debugf("%v mounts change", inspectConfigs.ContainerId)
	}

	outCfg, err := litedb.GetContainerOutConfig(in.ContainerId)
	if err != nil {
		log.Warnf("GetContainerOutConfig id:%v, err:%v", in.ContainerId, err)
		outCfg = &litedb.ContainerOutConfig{
			ContainerID:   in.ContainerId,
			ContainerName: cfgs.ContainerName,
			Config: litedb.KyConfig{
				IpcName: "",
				IpcID:   "",
			},
		}
		litedb.CreateContainerOutConfig(outCfg)
	}

	// 持久化额外盘列表：有传 disks、或挂载变更导致删盘/清空时须写库（含清空为 0 块盘）
	if !disksEqual(inspectConfigs.Disks, in.Disks) &&
		(len(in.Disks) > 0 || (change&docker.MountBit != 0 && len(inspectConfigs.Disks) > 0)) {
		outCfg.Config.Disks = toOutDiskConfigs(in.Disks)
		_ = litedb.UpdateContainerOutConfig(outCfg)
	}

	{
		// 如果当前传递过来的和以前的不一样
		if strings.TrimSpace(outCfg.Config.IpcName) != strings.TrimSpace(in.Ipcname) {
			// 获取 ipcBase 容器的容器ID
			if strings.TrimSpace(in.Ipcname) != "" {
				ipcInfo, err := litedb.GetIpcConfigByName(strings.TrimSpace(in.Ipcname))
				if err != nil {
					log.Warnf("Update litedb.GetIpcConfigByName %v, err: %v", in.Ipcname, err)
				} else {
					// 更新数据库
					outCfg.Config.IpcName = strings.TrimSpace(in.Ipcname)
					outCfg.Config.IpcID = ipcInfo.ContainerID
					litedb.UpdateContainerOutConfig(outCfg)
					change |= docker.IpcBit
				}
			} else {
				outCfg.Config.IpcName = ""
				outCfg.Config.IpcID = ""
				litedb.UpdateContainerOutConfig(outCfg)
				change |= docker.IpcBit
			}
		}
	}

	if in.GetMiscConfig() != nil {
		if outCfg.Config.AppRun != in.GetMiscConfig().GetAppRun() {
			outCfg.Config.AppRun = in.GetMiscConfig().GetAppRun()
			litedb.UpdateContainerOutConfig(outCfg)
		}
		go s.appEntrySync(in.GetMiscConfig().GetAppRun(), cfgs.ContainerName)
	}

	log.Warnf("change: %v docker.NoneBit: %v", change, docker.NoneBit)
	if change != docker.NoneBit {
		if err = docker.ModifyContainerConfig(inspectConfigs.ContainerId, change, envs, mountMap); err != nil {
			log.Infof("UpdateContainerConfig err=%v", err)
			return nil, rpc.ErrInternal
		}
		log.Infof("status:%v", inspectConfigs.Status)
		timeout := time.Second
		if inspectConfigs.Status == "running" {
			if err = cli.ContainerRestart(context.Background(), in.ContainerId, &timeout); err != nil {
				log.Warnf("restart id=%v %v", in.ContainerId, err)
			}
		} else if !diskLayoutChanged {
			if err := cli.ContainerStart(context.Background(), in.ContainerId, types.ContainerStartOptions{}); err != nil {
				log.Warnf("start id=%v %v", in.ContainerId, err)
			}
			if err := cli.ContainerStop(context.Background(), in.ContainerId, &timeout); err != nil {
				log.Warnf("stop id=%v %v", in.ContainerId, err)
			}
		} else {
			// 磁盘创建/修改要求离线：此处不做 start/stop，仅在下次用户主动启动时生效
		}
		log.Infof("modify %v end, change:%v", in.ContainerId, change)
	}

	s.disklimit(cfgs.ContainerName, in)

	newDisksForBlkio := in.Disks
	if newDisksForBlkio == nil {
		newDisksForBlkio = []*pb.ContainerDisk{}
	}
	// 有 disks 请求时合并 blkio；挂载变更且曾配置过额外盘时也要跑（例如删光额外盘须从 cgroup 去掉 loop 条目）
	if len(newDisksForBlkio) > 0 || (change&docker.MountBit != 0 && len(inspectConfigs.Disks) > 0) {
		if err := applyExtraDiskBlkioLimits(in.ContainerId, inspectConfigs.Uuid, newDisksForBlkio, inspectConfigs.Disks); err != nil {
			log.Warnf("applyExtraDiskBlkioLimits container=%s err=%v", in.ContainerId, err)
		}
	}
	if change&docker.MountBit != 0 && len(inspectConfigs.Disks) > 0 {
		CleanupRemovedExtraDiskHostFiles(inspectConfigs.Uuid, newDisksForBlkio, inspectConfigs.Disks)
	}

	// 处理磁盘大小限制的更新（失败则整个 Update 失败）
	if err := s.updateDiskLimit(cli, in, inspectConfigs); err != nil {
		log.Warnf("UpdateDiskLimit failed: container=%v err=%v", in.ContainerId, err)
		return nil, err
	}

	if netlog.Detail != "" {
		runtimeLogChan <- &netlog
	}

	return &reply, nil
}

func (s *ContainerServer) UpdateContainerVersion(ctx context.Context, in *pb.UpdateContainerVersionRequest) (*pb.UpdateContainerVersionReply, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	containerId := in.ContainerId

	cfgs, err := litedb.GetContainerConfig(containerId)
	if err != nil {
		log.Warnf("db get container configs id=%v err=%v", containerId, err)
		return nil, rpc.ErrInternal
	}

	// inspect container
	configs, _, err := s.inspect(containerId, true)
	if err != nil {
		log.Warnf("inspect container=%v err=%v", containerId, err)
		return nil, rpc.ErrInternal
	}

	// remove old container
	if err := s.remove(cli, containerId, true, false); err != nil {
		log.Warnf("remove container=%v err=%v", containerId, err)
		return nil, rpc.ErrInternal
	}

	// create new contaienr
	configs.Image = in.ImgName + ":" + in.ImgVersion

	configs.SecurityConfig = cfgs.SecurityConfig
	id, err := s.create(in.NodeId, configs, nil) // netlog
	if err != nil {
		log.Warnf("create container err=%v", err)
		return nil, rpc.ErrInternal
	}

	cfgs.ContainerID = id
	litedb.UpdateContainerConfig(cfgs)

	// 更新 container_out_configs 表
	outCfg, err := litedb.GetContainerOutConfigByName(cfgs.ContainerName)
	if err != nil {
		log.Warnf("GetContainerOutConfigByName(%v) err=%v", cfgs.ContainerName, err)
	} else {
		outCfg.ContainerID = id
		litedb.UpdateContainerOutConfig(outCfg)
	}

	// 更新 app_entries 表
	appEntry, err := litedb.ListAppEntry(containerId)
	if err != nil {
		log.Warnf("ListAppEntry(%v) err=%v", containerId, err)
	} else {
		for _, entry := range appEntry {
			entry.ContainerID = id
			litedb.UpdateAppEntry(entry)
		}
	}

	nlimitdata, err := litedb.ListNetworkLimit(containerId)
	if err == nil {
		for _, entry := range nlimitdata {
			entry.ContainerID = id
			litedb.UpdateNetworkLimit(entry)
		}
	}

	return &pb.UpdateContainerVersionReply{}, nil
}

func (s *ContainerServer) updateNetwork(ctx context.Context, cli *client.Client, containerID string, networks []*pb.NetworkConfig, netlog *db.RuntimeLog) error {
	if len(networks) == 0 {
		return nil
	}

	info, err := cli.ContainerInspect(context.Background(), containerID)
	if err != nil {
		log.Warnf("ContainerInspect: %v", err)
		return transDockerError(err)
	}

	var addNetworkLog []string // 添加网络日志
	var delNetworkLog []string // 删除网络日志
	var modNetworkLog []string // 修改网络日志

	if info.NetworkSettings == nil {
		for _, v := range networks {
			dockerNetworkConnect(ctx, cli, containerID, v)
			if v.IpAddress != "" {
				addNetworkLog = append(addNetworkLog, v.IpAddress)
			}
		}
		return nil
	}

	m := make(map[string]bool, len(networks))
	for _, v := range networks {
		m[v.Interface] = true
	}

	for k := range info.NetworkSettings.Networks {
		if _, ok := m[k]; ok {
			continue
		}
		dockerNetworkDisconnect(ctx, cli, containerID, k) // 被删除的连接
		ipstr := info.NetworkSettings.Networks[k].IPAddress
		if ipstr != "" {
			delNetworkLog = append(delNetworkLog, ipstr)
		}

		// 删除容器里面的 ifb 网卡信息
		data, err := litedb.GetNetworkLimitByNic(containerID, k)
		if err == nil {
			delContainerNicIfb(containerID, data.ContainerInterfaceName)
		}
		// 删除网卡配置信息
		litedb.DelNetworkLimitByDockNic(containerID, k)
	}

	for _, v := range networks {
		_, ok := info.NetworkSettings.Networks[v.Interface]
		if !ok {
			dockerNetworkConnect(ctx, cli, containerID, v) // 新连接
			if v.IpAddress != "" {
				addNetworkLog = append(addNetworkLog, v.IpAddress)
			}
			s.ContainerTCConfig(containerID, v.Interface)
			continue
		}

		// 修改IP
		if v.IpAddress != info.NetworkSettings.Networks[v.Interface].IPAddress {
			dockerNetworkDisconnect(ctx, cli, containerID, v.Interface)
			dockerNetworkConnect(ctx, cli, containerID, v)
			dstStr := "dhcp"
			if v.IpAddress != "" {
				dstStr = v.IpAddress
			}
			modNetworkLog = append(modNetworkLog, fmt.Sprintf("%s->%s", info.NetworkSettings.Networks[v.Interface].IPAddress, dstStr))
		}
	}

	if netlog != nil && len(modNetworkLog) > 0 {
		netlog.Detail = netlog.Detail + "修改网络: [" + strings.Join(modNetworkLog, ",") + "] "
	}
	if netlog != nil && len(delNetworkLog) > 0 {
		netlog.Detail = netlog.Detail + "删除网络: [" + strings.Join(delNetworkLog, ",") + "] "
	}
	if netlog != nil && len(addNetworkLog) > 0 {
		netlog.Detail = netlog.Detail + "添加网络: [" + strings.Join(addNetworkLog, ",") + "]"
	}

	return nil
}

func (s *ContainerServer) remove(cli *client.Client, containerID string, force bool, delapp bool) error {
	if cli == nil {
		c, err := docker.Client()
		if err != nil {
			return rpc.ErrInternal
		}
		cli = c
	}

	configs, _, err := s.inspect(containerID, false)
	if err != nil {
		log.Warnf("inspect container=%v err=%v", containerID, err)
		return err
	}

	if !force && configs.Status == "running" {
		return rpc.ErrRemoveContainerWhenRunning
	}

	opts := types.ContainerRemoveOptions{RemoveVolumes: true, Force: force}
	if err := cli.ContainerRemove(context.Background(), containerID, opts); err != nil {
		log.Warnf("ContainerRemove: id=%v %v", containerID, err)
		return rpc.ErrInternal
	}

	if err := kysec.CleanFileAccess(containerID); err != nil {
		log.Warnf("CleanFileAccess container=%v err=%v", containerID, err)
	}
	if err := kysec.CleanWhiteList(containerID); err != nil {
		log.Warnf("CleanWhiteList container=%v err=%v", containerID, err)
	}
	if err := kysec.CleanNProcRule(containerID); err != nil {
		log.Warnf("RemoveRule container=%v err=%v", containerID, err)
	}

	if err := opensnitch.RemoveRule(containerID); err != nil {
		log.Warnf("RemoveRule container=%v err=%v", containerID, err)
	}

	if err := removeContainerGraphicSetup(containerID); err != nil {
		log.Warnf("removeContainerGraphicSetup container=%v err=%v", containerID, err)
	}

	// 清理容器的磁盘大小限制（loop device）
	if err := removeContainerDiskLimit(containerID); err != nil {
		log.Warnf("RemoveContainerDiskLimit container=%v err=%v", containerID, err)
	}

	uuid := strings.TrimSpace(configs.Uuid)
	if uuid == "" {
		if cc, err := litedb.GetContainerConfig(containerID); err == nil && cc != nil {
			uuid = strings.TrimSpace(cc.UUID)
		}
	}
	RemoveContainerExtraDisksData(uuid)

	// 清理容器的磁盘调整任务
	if err := litedb.DeleteDiskResizeTaskByContainerID(containerID); err != nil {
		log.Warnf("DeleteDiskResizeTaskByContainerID container=%v err=%v", containerID, err)
	}

	if delapp { // 更新容器版本的时候不能删
		appEntry, err := litedb.ListAppEntry(containerID)
		if err == nil {
			var ids []int64
			for _, app := range appEntry {
				ids = append(ids, app.ID)
			}
			litedb.RemoveAppEntry(ids)
		}

		// 删除容器的网卡限速配置
		litedb.DelNetworkLimit(containerID)
	}

	fileName := containerID + "-" + configs.Name
	iptables.ContainerRemveIPtables(fileName)

	if err := authz.DelSensitiveContainers(configs.Name, containerID); err != nil {
		log.Warnf("DelSensitiveContainers err=%v", err)
	}

	// 移除残余文件夹数据
	hostPath := filepath.Join(common.Config.Agent.ContainerExtraDataBasedir, configs.Name)
	log.Warnf("remove all : %v", hostPath)
	os.RemoveAll(hostPath)

	return nil
}

func (s *ContainerServer) Remove(ctx context.Context, in *pb.RemoveRequest) (*pb.RemoveReply, error) {
	if (len(in.Ids)) <= 0 || len(in.Ids[0].ContainerIds) <= 0 {
		return nil, rpc.ErrInvalidArgument
	}

	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	var reply pb.RemoveReply
	for _, id := range in.Ids[0].ContainerIds {
		err := s.remove(cli, id, false, true)
		if err != nil {
			var faileReason string
			if s, _ := status.FromError(err); s != nil {
				faileReason = s.Message()
			}
			reply.FailInfos = append(reply.FailInfos, &pb.ContainerFailInfo{
				ContainerId: id,
				FailReason:  faileReason,
			})
			reply.FailIds = append(reply.FailIds, id)
			continue
		}
		litedb.RemoveContainerConfig([]string{id})
		litedb.DeleteContainerOutConfigByIDs([]string{id})

		reply.OkIds = append(reply.OkIds, id)
	}

	litedb.RemoveContainerConfig(reply.OkIds)
	litedb.DeleteContainerOutConfigByIDs(reply.OkIds)

	go s.removeContainerBackups(reply.OkIds)
	return &reply, nil
}

func (s *ContainerServer) removeContainerBackups(ids []string) error {
	backups, err := litedb.QueryContainerBackupByContainer(ids)
	if err != nil {
		log.Warnf("QueryContainerBackupByContainer err=%v", err)
		return err
	}

	for _, b := range backups {
		docker.RemoveImage(context.Background(), b.ImageRef, false)
	}

	litedb.RemoveContainerBackup(backups)
	return nil
}

func (s *ContainerServer) inspect(id string, backup bool) (*pb.ContainerConfigs, int, error) {
	cli, err := docker.Client()
	if err != nil {
		return nil, 0, rpc.ErrInternal
	}

	info, _, err := cli.ContainerInspectWithRaw(context.Background(), id, true)
	if err != nil {
		log.Warnf("ContainerInspectWithRaw: %v", err)
		return nil, 0, transDockerError(err)
	}

	configs := &pb.ContainerConfigs{
		ContainerId:   info.ID,
		Name:          strings.TrimPrefix(info.Name, "/"),
		Image:         info.Image,
		ResourceLimit: &pb.ResourceLimit{},
		MiscConfig:    &pb.ContainerMiscConfig{},
	}

	var pid int
	if info.State != nil {
		configs.Status = containerListStateOverride(info.ID, info.State.Status)
		pid = info.State.Pid
	}

	if info.Config != nil {
		s.inspectConfig(cli, info.Config, configs)
	}

	for _, m := range info.Mounts {
		configs.Mounts = append(configs.Mounts, &pb.Mount{
			Type:     string(m.Type),
			Source:   m.Source,
			Target:   m.Destination,
			ReadOnly: !m.RW,
		})
	}

	var w, r int64 = 0, 0
	var AppRun bool
	var disks []*pb.ContainerDisk
	outCfg, err := litedb.GetContainerOutConfig(info.ID)
	if err != nil {
		w = 0
		r = 0
	} else {
		w = outCfg.Config.DiskWbw
		r = outCfg.Config.DiskRbw
		AppRun = outCfg.Config.AppRun
		disks = fromOutDiskConfigs(outCfg.Config.Disks)
	}

	if info.HostConfig != nil {
		configs.RestartPolicy = &pb.RestartPolicy{
			Name:     info.HostConfig.RestartPolicy.Name,
			MaxRetry: int32(info.HostConfig.RestartPolicy.MaximumRetryCount),
		}

		configs.ResourceLimit = &pb.ResourceLimit{
			CpuLimit:        float64(info.HostConfig.Resources.NanoCPUs) / 1e9,
			CpuPrio:         fromCPUShares(info.HostConfig.Resources.CPUShares),
			DiskPrio:        fromBlkioWeight(info.HostConfig.Resources.BlkioWeight),
			MemoryLimit:     float64(info.HostConfig.Resources.Memory) / megaBytes,
			MemorySoftLimit: float64(info.HostConfig.Resources.MemoryReservation) / megaBytes,
			DiskWbw:         w,
			DiskRbw:         r,
		}

		// 从数据库读取磁盘限制
		outCfg, err := litedb.GetContainerOutConfig(info.ID)
		if err == nil && outCfg.Config.DiskLimit > 0.0 {
			configs.ResourceLimit.DiskLimit = outCfg.Config.DiskLimit
			log.Debugf("Get Disk Limit from db container=%s diskLimit=%.2fMB", info.ID[:12], configs.ResourceLimit.DiskLimit)
		}

		if info.HostConfig.IpcMode.IsContainer() {
			parts := strings.SplitN(string(info.HostConfig.IpcMode), ":", 2) // parts[1] 为 IPC 容器的容器ID
			// 容器ID转换为 ipc 名称
			cfg, err := litedb.GetIpcConfigByID(strings.TrimSpace(parts[1]))
			if err != nil {
				configs.Ipcname = ""
			} else {
				if cfg != nil {
					configs.Ipcname = cfg.ContainerName
				}
			}
		}
	}

	configs.MiscConfig.AppRun = AppRun
	configs.Disks = disks

	if info.NetworkSettings != nil {
		s.inspectNetwork(info.ID, backup, info.NetworkSettings, configs)
	}

	if info.Config.Cmd != nil {
		configs.Cmd = strings.Join(info.Config.Cmd, " ")
	}

	return configs, pid, nil
}

func (s *ContainerServer) inspectConfig(cli *client.Client, config *container.Config, ret *pb.ContainerConfigs) {
	// if image tag exists, use the tag, if not use image id
	if _, _, err := cli.ImageInspectWithRaw(context.Background(), config.Image); err == nil {
		ret.Image = config.Image
	}

	if v, ok := config.Labels["KS_SCMC_DESC"]; ok {
		ret.Desc = v
	}

	if v, ok := config.Labels["KS_SCMC_UUID"]; ok {
		ret.Uuid = v
	}

	if len(config.Env) > 0 {
		ret.Envs = make([]*pb.EnvVar, 0, len(config.Env))
		for _, e := range config.Env {
			parts := strings.SplitN(e, "=", 2)
			if len(parts) >= 2 {
				ret.Envs = append(ret.Envs, &pb.EnvVar{
					Key:   parts[0],
					Value: parts[1],
				})
			}
		}
		/*
				ret.Envs = make(map[string]string, len(config.Env))
				for _, e := range config.Env {
					parts := strings.SplitN(e, "=", 2)
					if len(parts) >= 2 {
						ret.Envs[parts[0]] = parts[1]
					}
				}
		// */
	}

	// 返回容器主机名
	ret.Hostname = config.Hostname
}

func (s *ContainerServer) inspectNetwork(id string, backup bool, settings *types.NetworkSettings, ret *pb.ContainerConfigs) {
	for iface, m := range settings.Networks {
		if isPredefinedNetwork(iface) {
			continue // 需要忽略默认创建的网络连接
		}
		var nwbw, nrbw float64 = 0, 0
		data, err := litedb.GetNetworkLimitByNic(id, iface)
		if err == nil {
			nwbw = data.NetWbw
			nrbw = data.NetRbw
		}

		var ipAddr string
		if m.IPAMConfig != nil {
			ipAddr = m.IPAMConfig.IPv4Address // 返回用户填的IP地址
		}

		if !backup && m.IPAddress != "" {
			ipAddr = m.IPAddress // 非备份情况下，当用户没填IP地址，返回运行时IP
		}

		ret.Networks = append(ret.Networks, &pb.NetworkConfig{
			Interface:   iface,
			ContainerId: id,
			IpAddress:   ipAddr,
			IpPrefixLen: int32(m.IPPrefixLen),
			MacAddress:  m.MacAddress,
			Gateway:     m.Gateway,
			NetWbw:      nwbw,
			NetRbw:      nrbw,
		})
	}
}

func (s *ContainerServer) Inspect(ctx context.Context, in *pb.InspectRequest) (*pb.InspectReply, error) {
	data, err := litedb.GetContainerConfig(in.ContainerId)
	if err != nil {
		log.Infof("db get container configs id=%v err=%v", in.ContainerId, err)
		return nil, rpc.ErrDatabaseFail
	}

	configs, _, err := s.inspect(in.ContainerId, false)
	if err != nil {
		return nil, err
	}
	configs.SecurityConfig = data.SecurityConfig

	return &pb.InspectReply{Configs: configs}, nil
}

func (s *ContainerServer) MonitorHistory(ctx context.Context, in *pb.MonitorHistoryRequest) (*pb.MonitorHistoryReply, error) {
	now := time.Now()
	if in.StartTime >= in.EndTime || in.Interval < 1 || in.StartTime < now.Add(-time.Hour*24*10).Unix() {
		log.Info("MonitorHistory invalid time args")
		return nil, rpc.ErrInvalidArgument
	}

	containerName := "/" // query influxdb need container name, "/" for query the host

	memInfo, err := mem.VirtualMemory()
	if err != nil {
		log.Infof("VirtualMemory err=%v", err)
		return nil, err
	}

	rscLimit := pb.ResourceLimit{
		CpuLimit:    float64(numCPU()),
		MemoryLimit: float64(memInfo.Total) / megaBytes,
	}

	if in.ContainerId != "" {
		cli, err := docker.Client()
		if err != nil {
			return nil, rpc.ErrInternal
		}
		info, err := cli.ContainerInspect(context.Background(), in.ContainerId)
		if err != nil {
			log.Infof("ContainerInspect:  %v", err)
			return nil, transDockerError(err)
		}

		containerName = strings.TrimPrefix(info.Name, "/")
		if info.HostConfig != nil {
			if info.HostConfig.NanoCPUs > 0 {
				rscLimit.CpuLimit = float64(info.HostConfig.NanoCPUs) / 1e9
			}
			if info.HostConfig.Memory > 0 {
				rscLimit.MemoryLimit = float64(info.HostConfig.Memory) / megaBytes
			}
			if info.HostConfig.MemoryReservation > 0 {
				rscLimit.MemorySoftLimit = float64(info.HostConfig.MemoryReservation) / megaBytes
			}
		}
	}

	r, err := influxdbQuery(in.StartTime, in.EndTime, uint(in.Interval), containerName)
	if err != nil {
		log.Infof("query influxdb error=%v", err)
		return nil, rpc.ErrInternal
	}
	// CPU 使用量按核数/限制封顶，避免图表显示超过 (核数×100)%
	if rscLimit.CpuLimit > 0 && r.CpuUsage != nil {
		for _, s := range r.CpuUsage {
			if s.Value > rscLimit.CpuLimit {
				s.Value = rscLimit.CpuLimit
			}
		}
	}

	r.RscLimit = &rscLimit
	return r, nil
}

func (*ContainerServer) CreateBackup(ctx context.Context, in *pb.CreateBackupRequest) (*pb.CreateBackupReply, error) {
	if in.ContainerId == "" {
		return nil, rpc.ErrInvalidArgument
	}
	if in.BackupName == "" {
		now := time.Now()
		in.BackupName = now.Format("20060102150405") + fmt.Sprintf("%d", now.Nanosecond()/1000000)
	}

	if !args.BackupDesc.Check(in.BackupDesc) {
		return nil, status.Errorf(codes.InvalidArgument, "参数错误：备份描述无效")
	} else if !args.ImageVersion.Check(in.BackupName) {
		return nil, status.Errorf(codes.InvalidArgument, "参数错误：备份版本名无效")
	}

	cfgs, err := litedb.GetContainerConfig(in.ContainerId)
	if err != nil {
		log.Infof("GetContainerConfigs err=%v", err)
		return nil, rpc.ErrInternal
	}

	b, err := litedb.CreateContainerBackup(cfgs.UUID, in.BackupName, in.BackupDesc)
	if err != nil {
		if strings.HasPrefix(err.Error(), "UNIQUE constraint failed") {
			return nil, status.Errorf(codes.InvalidArgument, "已存在同名备份")
		}

		return nil, rpc.ErrInternal
	}

	b.ContainerID = in.ContainerId
	go addBackupJob(b)

	return &pb.CreateBackupReply{}, nil
}

func (*ContainerServer) UpdateBackup(ctx context.Context, in *pb.UpdateBackupRequest) (*pb.UpdateBackupReply, error) {
	if !args.BackupDesc.Check(in.BackupDesc) {
		return nil, status.Errorf(codes.InvalidArgument, "参数错误：备份描述无效")
	}

	b, err := litedb.QueryContainerBackupByID(in.Id)
	if err != nil {
		log.Infof("db.QueryContainerBackupByID err=%v", err)
		if err == db.ErrRecordNotFound {
			return nil, rpc.ErrNotFound
		}
		return nil, rpc.ErrInternal
	}

	b.BackupDesc = in.BackupDesc
	if err := litedb.UpdateContainerBackup(b); err != nil {
		log.Infof("db.UpdateContainerBackup err=%v", err)
		return nil, rpc.ErrInternal
	}

	return &pb.UpdateBackupReply{}, nil
}

func (*ContainerServer) RemoveBackup(ctx context.Context, in *pb.RemoveBackupRequest) (*pb.RemoveBackupReply, error) {
	b, err := litedb.QueryContainerBackupByID(in.Id)
	if err != nil {
		log.Infof("db.QueryContainerBackupByID err=%v", err)
		if err == db.ErrRecordNotFound {
			return nil, rpc.ErrNotFound
		}
		return nil, rpc.ErrInternal
	}

	cfgs, err := litedb.GetContainerConfigByUUID(b.UUID)
	if err != nil {
		log.Infof("db.GetContainerConfigsByUUID err=%v", err)
		if err == db.ErrRecordNotFound {
			return nil, rpc.ErrNotFound
		}
		return nil, rpc.ErrInternal
	}

	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	ci, err := cli.ContainerInspect(ctx, cfgs.ContainerID)
	if err != nil {
		log.Infof("ContainerInspect err=%v", err)
		return nil, rpc.ErrInternal
	}

	if ci.Config.Image == b.ImageRef {
		return nil, rpc.ErrRemoveContainerBackupWhenRunning
	}

	if err := litedb.RemoveContainerBackup(b); err != nil {
		log.Warnf("db remove backup record err=%v", err)
		return nil, rpc.ErrInternal
	}

	docker.RemoveImage(ctx, b.ImageRef, false)

	return &pb.RemoveBackupReply{}, nil
}

// rebindContainerDBAfterResume updates local DB rows from oldContainerID to newContainerID after backup resume recreates the container.
func rebindContainerDBAfterResume(oldContainerID, newContainerID string) error {

	containerConfig, err := litedb.GetContainerConfig(oldContainerID)
	if err != nil {
		log.Errorf("GetContainerConfig containerID=%s err=%v", oldContainerID, err)
		return rpc.ErrInternal
	}
	containerConfig.ContainerID = newContainerID
	if err := litedb.UpdateContainerConfig(containerConfig); err != nil {
		log.Errorf("db.UpdateContainerConfig err=%v", err)
		return rpc.ErrInternal
	}

	containerBackups, err := litedb.QueryContainerBackupByContainer([]string{oldContainerID})
	if err != nil {
		log.Errorf("QueryContainerBackupByContainer containerID=%s err=%v", oldContainerID, err)
		return rpc.ErrInternal
	}
	for _, bk := range containerBackups {
		bk.ContainerID = newContainerID
	}
	if err = litedb.UpdateContainerBackup(containerBackups); err != nil {
		log.Errorf("db.UpdateContainerBackup err=%v", err)
		return rpc.ErrInternal
	}

	outConfig, err := litedb.GetContainerOutConfig(oldContainerID)
	if err != nil {
		log.Errorf("GetContainerOutConfig containerID=%s err=%v", oldContainerID, err)
		return rpc.ErrInternal
	}
	if outConfig != nil {
		outConfig.ContainerID = newContainerID
		if err = litedb.UpdateContainerOutConfig(outConfig); err != nil {
			log.Errorf("db.UpdateContainerOutConfig err=%v", err)
			return rpc.ErrInternal
		}
	}

	apps, err := litedb.ListAppEntry(oldContainerID)
	if err != nil {
		log.Errorf("ListAppEntry containerID=%s err=%v", oldContainerID, err)
		return rpc.ErrInternal
	}
	for _, app := range apps {
		app.ContainerID = newContainerID
	}

	if len(apps) > 0 {
		if err := litedb.UpdateContainerApps(apps); err != nil {
			log.Errorf("db.UpdateContainerApps err=%v", err)
			return rpc.ErrInternal
		}
	}

	ipcConfig, err := litedb.GetIpcConfigByID(oldContainerID)
	if err != nil {
		log.Errorf("GetIpcConfigByID containerID=%s err=%v", oldContainerID, err)
		return rpc.ErrInternal
	}
	if ipcConfig != nil {
		ipcConfig.ContainerID = newContainerID
		if err := litedb.UpdateIpcConfig(ipcConfig); err != nil {
			log.Errorf("db.UpdateIpcConfig err=%v", err)
			return rpc.ErrInternal
		}
	}

	networkLimits, err := litedb.ListNetworkLimit(oldContainerID)
	if err != nil {
		log.Errorf("ListNetworkLimit containerID=%s err=%v", oldContainerID, err)
		return rpc.ErrInternal
	}
	for _, networkLimit := range networkLimits {
		networkLimit.ContainerID = newContainerID
	}
	if len(networkLimits) > 0 {
		if err := litedb.UpdateNetworkLimits(networkLimits); err != nil {
			log.Errorf("db.UpdateNetworkLimits err=%v", err)
			return rpc.ErrInternal
		}
	}

	return nil
}

func (s *ContainerServer) ResumeBackup(ctx context.Context, in *pb.ResumeBackupRequest) (*pb.ResumeBackupReply, error) {
	b, err := litedb.QueryContainerBackupByID(in.BackupId)
	if err != nil {
		log.Infof("db.QueryContainerBackupByID err=%v", err)
		if err == db.ErrRecordNotFound {
			return nil, rpc.ErrNotFound
		}
		return nil, rpc.ErrInternal
	}

	if b.Status != int8(pb.BACKUP_STATUS_SUCCEED) && b.ContainerID != in.ContainerId {
		log.Infof("invalid backup=%+v target container=%v", b, in.ContainerId)
		return nil, rpc.ErrInvalidArgument
	}

	cfgs, err := litedb.GetContainerConfigByUUID(b.UUID)
	if err != nil {
		log.Warnf("db get container configs uuid=%v err=%v", b.UUID, err)
		return nil, rpc.ErrInternal
	}

	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}

	// inspect container
	configs, _, err := s.inspect(in.ContainerId, true)
	if err != nil {
		log.Warnf("inspect container=%v err=%v", in.ContainerId, err)
		return nil, rpc.ErrInternal
	}

	// remove old container
	if err := s.remove(cli, in.ContainerId, true, true); err != nil {
		log.Warnf("remove container=%v err=%v", in.ContainerId, err)
		return nil, rpc.ErrInternal
	}

	// create new contaienr
	configs.Image = b.ImageRef
	configs.SecurityConfig = cfgs.SecurityConfig
	id, err := s.create(in.NodeId, configs, nil) // netlog
	if err != nil {
		log.Warnf("create container err=%v", err)
		return nil, rpc.ErrInternal
	}

	if err := rebindContainerDBAfterResume(in.ContainerId, id); err != nil {
		return nil, err
	}

	return &pb.ResumeBackupReply{ContainerId: id}, nil
}

func (*ContainerServer) ListBackup(ctx context.Context, in *pb.ListBackupRequest) (*pb.ListBackupReply, error) {
	cfgs, err := litedb.GetContainerConfig(in.ContainerId)
	if err != nil {
		log.Infof("GetContainerConfigs err=%v", err)
		return nil, rpc.ErrInternal

	}
	data, err := litedb.QueryContainerBackupByUUID(cfgs.UUID)
	if err != nil {
		log.Infof("db.QueryContainerBackupByUUID err=%v", err)
		return nil, rpc.ErrInternal
	}

	var reply pb.ListBackupReply
	for _, b := range data {
		reply.Data = append(reply.Data, &pb.ContainerBackup{
			Id:         b.ID,
			Uuid:       b.UUID,
			BackupName: b.BackupName,
			BackupDesc: b.BackupDesc,
			ImageRef:   b.ImageRef,
			ImageSize:  b.ImageSize,
			Status:     int64(b.Status),
			CreatedAt:  b.CreatedAt,
		})
	}

	return &reply, nil
}

func (*ContainerServer) ListBackupImage(ctx context.Context, in *pb.ListBackupImageRequest) (*pb.ListBackupImageReply, error) {
	backups, err := litedb.ListContainerBackup()
	if err != nil {
		return nil, rpc.ErrDatabaseFail
	}

	var r pb.ListBackupImageReply
	for _, b := range backups {
		r.Images = append(r.Images, b.ImageRef)
	}

	return &r, nil
}

func addBackupJob(b *litedb.ContainerBackup) {
	cli, err := docker.Client()
	if err != nil {
		log.Warnf("create docker cli err=%v", err)
		b.Status = 2
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), common.Config.Agent.BackupTimeoutDuration())
	defer cancel()

	info, err := cli.ContainerInspect(ctx, b.ContainerID)
	if err != nil {
		log.Warnf("inspect container=%v err=%v", b.ContainerID, err)
		b.Status = 2
		if err := litedb.UpdateContainerBackup(b); err != nil {
			log.Errorf("db.UpdateContainerBackup err=%v", err)
		}
		return
	}

	if info.Config == nil {
		log.Warnf("inspect container=%v .Config=nil", b.ContainerID)
		b.Status = 2
		if err := litedb.UpdateContainerBackup(b); err != nil {
			log.Errorf("db.UpdateContainerBackup err=%v", err)
		}
		return
	}

	b.ImageRef = strings.Split(info.Config.Image, ":")[0] + ":bk-" + b.BackupName
	newImage, err := cli.ContainerCommit(ctx, b.ContainerID, types.ContainerCommitOptions{
		Reference: b.ImageRef,
		Pause:     true,
	})
	if err != nil {
		log.Warnf("commit container=%v err=%v", b.ContainerID, err)
		b.Status = 2
		if err := litedb.UpdateContainerBackup(b); err != nil {
			log.Errorf("db.UpdateContainerBackup err=%v", err)
		}
		return
	}

	imageInfo, _, err := cli.ImageInspectWithRaw(ctx, newImage.ID)
	if err != nil {
		log.Warnf("inspect image=%v err=%v", newImage.ID, err)
		b.Status = 2
	} else {
		log.Debugf("backup id=%v finished", b.ID)
		b.ImageID = strings.TrimPrefix(newImage.ID, "sha256:")
		b.ImageSize = imageInfo.Size
		b.Status = 1
	}

	log.Debugf("AddBackupJob UpdateContainerBackup")
	if err := litedb.UpdateContainerBackup(b); err != nil {
		log.Errorf("db.UpdateContainerBackup err=%v", err)
	}
}

func (*ContainerServer) ExportBackup(in *pb.ExportBackupRequest, stream pb.Container_ExportBackupServer) error {
	b, err := litedb.QueryContainerBackupByID(in.BackupId)
	if err != nil {
		log.Warnf("QueryContainerBackupByID err=%v", err)
		return rpc.ErrInternal

	}

	if b.Status != int8(pb.BACKUP_STATUS_SUCCEED) {
		return status.Error(codes.Internal, "备份失败，无法导出")
	}

	cli, err := docker.Client()
	if err != nil {
		return rpc.ErrInternal
	}

	img, _, err := cli.ImageInspectWithRaw(context.Background(), b.ImageRef)
	if err != nil {
		if docker.IsErrNotFound(err) {
			return rpc.ErrNotFound
		}
		log.Warnf("ImageInspectWithRaw err=%v", err)
		return rpc.ErrInternal
	}

	chunk := pb.ExportBackupReply{
		ImgSize:    img.Size,
		ImgName:    strings.Split(b.ImageRef, ":")[0],
		ImgVersion: in.ImgVersion,
	}
	if err := stream.Send(&chunk); err != nil {
		log.Warnf("ExportBackup send image info err=%v", err)
		return rpc.ErrInternal
	}

	r, err := cli.ImageSave(context.Background(), []string{b.ImageRef})
	if err != nil {
		log.Warnf("ImageSave err=%v", err)
		return rpc.ErrInternal
	}
	defer r.Close()

	chunk.ImgSize = 0
	chunk.ImgName = ""
	chunk.ImgVersion = ""
	buf := make([]byte, 16*1024)
	for {
		n, err := r.Read(buf)
		if err != nil {
			if err == io.EOF {
				break
			}
			log.Warnf("read image content err=%v", err)
			return rpc.ErrInternal
		}
		chunk.Data = buf[:n]
		if err := stream.Send(&chunk); err != nil {
			log.Warnf("ExportBackup send stream err=%v", err)
			return rpc.ErrInternal
		}
	}
	return nil
}

func (*ContainerServer) InspectBackup(ctx context.Context, in *pb.InspectBackupRequest) (*pb.InspectBackupReply, error) {
	b, err := litedb.QueryContainerBackupByID(in.BackupId)
	if err != nil {
		log.Warnf("GetContainerConfigs err=%v", err)
		return nil, rpc.ErrInternal

	}

	var reply pb.InspectBackupReply
	reply.Backup = &pb.ContainerBackup{
		Id:         b.ID,
		Uuid:       b.UUID,
		BackupName: b.BackupName,
		BackupDesc: b.BackupDesc,
		ImageRef:   b.ImageRef,
		ImageSize:  b.ImageSize,
		Status:     int64(b.Status),
		CreatedAt:  b.CreatedAt,
	}

	return &reply, nil
}

func (*ContainerServer) AddAppEntry(ctx context.Context, in *pb.AddAppEntryRequest) (*pb.AddAppEntryReply, error) {
	if in.App == nil {
		log.Warnf("AddAppEntry err=(in.App==nil)")
		return nil, rpc.ErrInvalidArgument
	}

	// 判断容器ID是否存在，不存在就不允许添加
	_, err := litedb.GetContainerConfig(in.App.ContainerId)
	if err != nil {
		log.Warnf("AddAppEntry err = %v (ContainerID = %v, Name = %v)", err, in.App.ContainerId, in.App.Name)
		return nil, rpc.ErrInvalidArgument
	}

	if err := litedb.AddAppEntry(&litedb.AppEntry{
		ContainerID: in.App.ContainerId,
		Name:        in.App.Name,
		ExePath:     in.App.ExePath,
		IsGUI:       in.App.IsGui,
	}); err != nil {
		log.Warnf("AddAppEntry err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	return &pb.AddAppEntryReply{}, nil
}

func (*ContainerServer) RemoveAppEntry(ctx context.Context, in *pb.RemoveAppEntryRequest) (*pb.RemoveAppEntryReply, error) {
	if len(in.AppIds) == 0 {
		return nil, rpc.ErrInvalidArgument
	}

	for _, appId := range in.AppIds {
		e, err := litedb.GetAppEntryByID(appId)
		if err != nil {
			log.Warnf("litedb.GetAppEntryByID err=%v", err)
			return nil, rpc.ErrDatabaseFail
		}

		if appIsRunning(ctx, e.IDResponse) {
			return nil, status.Errorf(codes.Internal, "%v正在运行,无法删除", e.Name)
		}
	}

	if err := litedb.RemoveAppEntry(in.AppIds); err != nil {
		log.Warnf("litedb.RemoveAppEntry err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	return &pb.RemoveAppEntryReply{}, nil
}

func (*ContainerServer) UpdateAppEntry(ctx context.Context, in *pb.UpdateAppEntryRequest) (*pb.UpdateAppEntryReply, error) {
	if in.App == nil {
		return nil, rpc.ErrInvalidArgument
	}

	e, err := litedb.GetAppEntryByID(in.App.Id)
	if err != nil {
		log.Warnf("litedb.GetAppEntryByID err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	if appIsRunning(ctx, e.IDResponse) {
		return nil, status.Error(codes.Internal, "应用正在运行")
	}

	e.ExePath = in.App.ExePath
	e.Name = in.App.Name
	e.IsGUI = in.App.IsGui
	if err := litedb.UpdateAppEntry(e); err != nil {
		log.Warnf("litedb.UpdateAppEntry err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	return &pb.UpdateAppEntryReply{}, nil
}

func (*ContainerServer) ListAppEntry(ctx context.Context, in *pb.ListAppEntryRequest) (*pb.ListAppEntryReply, error) {
	if in.ContainerId == "" {
		return nil, rpc.ErrInvalidArgument
	}

	entries, err := litedb.ListAppEntry(in.ContainerId)
	if err != nil {
		log.Warnf("litedb.ListAppEntry err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	var reply pb.ListAppEntryReply
	for _, e := range entries {
		reply.Apps = append(reply.Apps, &pb.AppEntry{
			Id:          e.ID,
			ContainerId: e.ContainerID,
			Name:        e.Name,
			ExePath:     e.ExePath,
			IsGui:       e.IsGUI,
			IsRunning:   appIsRunning(ctx, e.IDResponse),
		})
	}

	return &reply, nil
}

func (*ContainerServer) RunAppEntry(ctx context.Context, in *pb.RunAppEntryRequest) (*pb.RunAppEntryReply, error) {
	app, err := litedb.GetAppEntryByID(in.AppId)
	if err != nil {
		log.Warnf("litedb.GetAppEntryByID err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	if app.IsGUI {
		return nil, status.Error(codes.InvalidArgument, "无法运行GUI应用")
	}

	cli, err := docker.Client()
	if err != nil {
		log.Warnf("docker.Client err:%s", err)
		return nil, rpc.ErrInternal
	}

	if !containerIsRunning(ctx, cli, app.ContainerID) {
		return nil, status.Error(codes.InvalidArgument, "容器未运行")
	}

	if appIsRunningWithCli(ctx, cli, app.IDResponse) {
		return nil, status.Error(codes.Internal, "应用正在运行")
	}

	idRes, err := cli.ContainerExecCreate(ctx, app.ContainerID, types.ExecConfig{
		Cmd: strings.Split(app.ExePath, " "),
	})
	if err != nil {
		log.Warnf("ContainerExecCreate err=%v", err)
		return nil, rpc.ErrInternal
	}
	if idRes.ID == "" {
		log.Warnln("ContainerExecCreate exec ID empty")
		return nil, rpc.ErrInternal
	}

	if err := cli.ContainerExecStart(ctx, idRes.ID, types.ExecStartCheck{
		Detach: true,
		Tty:    false,
	}); err != nil {
		log.Warnf("ContainerExecStart err=%v", err)
		return nil, rpc.ErrInternal
	}

	app.IDResponse = idRes.ID
	if err := litedb.UpdateAppEntry(app); err != nil {
		log.Warnf("litedb.UpdateAppEntry err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	return &pb.RunAppEntryReply{}, nil
}

func (*ContainerServer) KillAppEntry(ctx context.Context, in *pb.KillAppEntryRequest) (*pb.KillAppEntryReply, error) {
	app, err := litedb.GetAppEntryByID(in.AppId)
	if err != nil {
		log.Warnf("litedb.GetAppEntryByID err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}

	if app.IsGUI {
		return nil, status.Error(codes.InvalidArgument, "无法停止GUI应用")
	}

	cli, err := docker.Client()
	if err != nil {
		log.Warnf("docker.Client err:%s", err)
		return nil, rpc.ErrInternal
	}

	if !containerIsRunning(ctx, cli, app.ContainerID) {
		return nil, status.Error(codes.InvalidArgument, "容器未运行")
	}

	execIns, err := cli.ContainerExecInspect(ctx, app.IDResponse)
	if err != nil {
		log.Warnf("cli.ContainerExecInspect err:%s", err)
		return nil, rpc.ErrInternal
	}

	if !execIns.Running {
		return nil, status.Error(codes.Internal, "应用未运行")
	}

	err = syscall.Kill(execIns.Pid, syscall.SIGKILL)
	if err != nil {
		log.Warnf("cli.ContainerExecInspect err:%s", err)
		return nil, status.Error(codes.Internal, "停止应用失败")
	}

	return &pb.KillAppEntryReply{}, nil
}

func (*ContainerServer) Pause(ctx context.Context, in *pb.PauseRequest) (*pb.PauseReply, error) {
	if in.ContainerId == "" {
		return nil, rpc.ErrInvalidArgument
	}
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}
	if err = cli.ContainerPause(ctx, in.ContainerId); err != nil {
		log.Errorf("ContainerPause: id=%v %v", in.ContainerId, err)
		return nil, transDockerError(err)
	}
	return &pb.PauseReply{}, nil
}

func (*ContainerServer) Unpause(ctx context.Context, in *pb.UnpauseRequest) (*pb.UnpauseReply, error) {
	if in.ContainerId == "" {
		return nil, rpc.ErrInvalidArgument
	}
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}
	if err = cli.ContainerUnpause(ctx, in.ContainerId); err != nil {
		log.Errorf("ContainerPause: id=%v %v", in.ContainerId, err)
		return nil, transDockerError(err)
	}
	return &pb.UnpauseReply{}, nil
}

func (*ContainerServer) LoadImage(in *pb.LoadRequest, stream pb.Container_LoadImageServer) error {
	if _, err := os.Stat(in.TarPath); err != nil {
		log.Errorf("file not found err: %v", err)
		return rpc.ErrInternal
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		defer pw.Close()
		file, err := os.Open(in.TarPath)
		if err != nil {
			log.Errorf("open file failed: %v", err)
			pw.CloseWithError(rpc.ErrNotFound)
			return
		}
		defer file.Close()
		buf := make([]byte, bufSize)
		for {
			n, err := file.Read(buf)
			if err != nil && err != io.EOF {
				log.Errorf("read tar file error: %v", err)
				pw.CloseWithError(err)
				return
			}
			if n > 0 {
				if _, err := pw.Write(buf[:n]); err != nil {
					log.Errorf("write to buf error: %v", err)
					return
				}
				if err == io.EOF {
					log.Infof("write to buf finished.")
					return
				}
			}
		}
	}()
	dockerCli, err := docker.ClientWithTimeout(dockerTimeout)
	if err != nil {
		log.Errorf("docker cli init error: %v", err)
	}
	defer dockerCli.Close()
	ctx, cancel := context.WithTimeout(stream.Context(), dockerTimeout)
	defer cancel()
	resp, err := dockerCli.ImageLoad(ctx, pr, false)
	if err != nil {
		log.Errorf("image loaded error: %v", err)
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(resp.Body)
	var lastPercent float32
	for {
		var msg jsonmessage.JSONMessage
		if err = decoder.Decode(&msg); err != nil {
			if err == io.EOF {
				return stream.Send(&pb.LoadProgress{
					Update: &pb.LoadProgress_Result{
						Result: &pb.LoadResult{
							Success: true,
							Detail:  "image load success",
						},
					},
				})
			}
			log.Errorf("response resolve failed: %v", err)
			return rpc.ErrInternal
		}
		if msg.Error != nil {
			return stream.Send(&pb.LoadProgress{
				Update: &pb.LoadProgress_Result{
					Result: &pb.LoadResult{
						Success: false,
						Detail:  msg.Error.Message,
					},
				},
			})
		}
		// 处理进度更新
		if msg.Progress != nil {
			currentPercent := calculatePercent(msg.Progress)
			if currentPercent != lastPercent {
				lastPercent = currentPercent
				if err := stream.Send(&pb.LoadProgress{
					Update: &pb.LoadProgress_Percent{Percent: currentPercent},
				}); err != nil {
					log.Errorf("image load progress update failed: %v", err)
					return rpc.ErrInternal
				}
			}
		}
		if msg.Stream != "" {
			if err := stream.Send(&pb.LoadProgress{
				Update: &pb.LoadProgress_Message{Message: msg.Stream},
			}); err != nil {
				log.Errorf("image load message update failed: %v", err)
				return rpc.ErrInternal
			}
		}
	}
}

func calculatePercent(p *jsonmessage.JSONProgress) float32 {
	if p.Total == 0 {
		return 0
	}
	return float32(p.Current) / float32(p.Total) * 100
}

func (s *ContainerServer) SetContainerExtraHosts(ctx context.Context, in *pb.SetHostsRequest) (reply *pb.SetHostsReply, err error) {
	hostsFile := path.Join(hostsPath, in.ContainerId, "hosts")
	content, err := ioutil.ReadFile(hostsFile)
	if err != nil {
		log.Errorf("read container hosts file failed: %v", err)
		return nil, rpc.ErrInternal
	}
	trimmedContent := strings.TrimRight(string(content), "\n")
	var processedLines []string
	for _, line := range in.ContainerExtrahosts {
		processedLine := strings.ReplaceAll(line, ":", " ")
		processedLines = append(processedLines, processedLine)
	}
	fullContent := trimmedContent + "\n" + strings.Join(processedLines, "\n") + "\n"
	newHostsFilePath := path.Join(hostsPath, in.ContainerId, "new_hosts")
	if err := ioutil.WriteFile(newHostsFilePath, []byte(fullContent), 0o644); err != nil {
		log.Errorf("write to new container hosts failed: %v", err)
		return nil, rpc.ErrInternal
	}
	ctx_, cancel := context.WithCancel(context.Background())
	defer cancel()
	inspectReq := &pb.InspectRequest{
		NodeId:      in.NodeId,
		ContainerId: in.ContainerId,
	}
	inspectResp, err := s.Inspect(ctx_, inspectReq)
	if err != nil {
		log.Errorf("inspect container id=%v  error: %v", in.ContainerId, err)
	}
	containerConfigs := inspectResp.Configs
	hostsMount := &pb.Mount{
		Type:        "bind",
		Source:      newHostsFilePath,
		Target:      "/etc/hosts",
		ReadOnly:    false,
		Consistency: "consistent",
	}
	containerConfigs.Mounts = append(containerConfigs.Mounts, hostsMount)
	updateRequest := &pb.UpdateRequest{
		NodeId:        in.NodeId,
		ContainerId:   in.ContainerId,
		ResourceLimit: containerConfigs.ResourceLimit,
		RestartPolicy: containerConfigs.RestartPolicy,
		Networks:      containerConfigs.Networks,
		Mounts:        containerConfigs.Mounts,
	}
	_, err = s.Update(ctx_, updateRequest)
	if err != nil {
		log.Errorf("update container id=%v hosts failed: %v", in.ContainerId, err)
		return nil, rpc.ErrInternal
	}
	return reply, nil
}

func (s *ContainerServer) SetContainerQuota(ctx context.Context, in *pb.SetQuotaRequest) (reply *pb.SetQuotaReply, err error) {
	// 先将配置写入数据库
	data := &db.ContainerLimits{
		NodeId:      in.NodeId,
		ContainerId: in.ContainerId,
		UploadSpeed: in.ContainerLimit.NetWbw,
		DownSpeed:   in.ContainerLimit.NetRbw,
	}
	if err := db.CreateContainerLimits(data); err != nil {
		log.Errorf("create  container limits failed: %v", err)
		return nil, rpc.ErrInternal
	}
	// 开启协程监听docker事件，监听到start restart事件后，处理容器的限速功能
	cli, err := docker.Client()
	if err != nil {
		return nil, rpc.ErrInternal
	}
	dm := GetDockerManager(cli)
	go dm.Start()
	return reply, nil
}

func (s *ContainerServer) GetContainerPid(containerId string) (int, error) {
	_, pid, err := s.inspect(containerId, false)
	if err != nil {
		return 0, fmt.Errorf("Get container Pid error: %v", err)
	}
	return pid, nil
}

func (*ContainerServer) GetContainerStats(ctx context.Context, in *pb.StatsRequest) (*pb.StatsReply, error) {
	// 这里并不关心 StatsRequest.HostId
	json_str, _ := docker.HandleStatsRequest()
	return &pb.StatsReply{StatsData: json_str}, nil
}

func (*ContainerServer) SyncAppConfig(ctx context.Context, in *pb.SyncAppEntryRequest) (*pb.SyncAppEntryReply, error) {
	if in.GetVip() != strings.TrimSpace(common.Config.Controller.VirtualIP) {
		return &pb.SyncAppEntryReply{}, nil
	}

	if in.GetName() == "" {
		return &pb.SyncAppEntryReply{}, nil
	}

	outCfg, err := litedb.GetContainerOutConfigByName(in.GetName())
	if err != nil {
		if err == db.ErrRecordNotFound {
			outCfg := &litedb.ContainerOutConfig{
				ContainerID:   in.GetName(), // 这个时候还没有创建容器，用容器名称代替ID
				ContainerName: in.GetName(),
				Config: litedb.KyConfig{
					AppRun: in.AppRun,
				},
			}
			litedb.CreateContainerOutConfig(outCfg)
		}
		return &pb.SyncAppEntryReply{}, nil
	}

	if outCfg.Config.AppRun != in.AppRun {
		outCfg.Config.AppRun = in.AppRun
		litedb.UpdateContainerOutConfig(outCfg)
	}

	return &pb.SyncAppEntryReply{}, nil
}
