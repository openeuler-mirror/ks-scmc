package thriftapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.apache.org/thrift.git/lib/go/thrift"
	"github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	containerPB "scmc/rpc/pb/container"
	imagePB "scmc/rpc/pb/image"
	"scmc/rpc/pb/logging"
	networkPB "scmc/rpc/pb/network"
	nodePB "scmc/rpc/pb/node"
	securityPB "scmc/rpc/pb/security"
	"scmc/server/args"
	"scmc/server/controller/internal"
	"scmc/thrift/gen-go/ksscmc"
)

type KsScmcHandler struct{}

func (h *KsScmcHandler) InstallContainer(nodeName string, image string, ver string, name string, desc string) (r string, err error) {
	code, err := h.installContainerInternal(nodeName, image, ver, name)
	return Response2String(code), nil
}

func (h *KsScmcHandler) installContainerInternal(nodeNameorip string, imageName string, imageVer string, containerName string) (int32, error) {
	// 通过node_nameorip查找node的ID
	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}
	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	r, err := networkPB.NewNetworkClient(conn).List(ctx_, &networkPB.ListRequest{})
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}
	networkInterfaceName := r.VirtualIfs[0].Name

	// 组装PB数据
	containerConfig := &containerPB.ContainerConfigs{
		Name:  containerName,
		Image: imageName + ":" + imageVer,
		Networks: []*containerPB.NetworkConfig{
			{Interface: networkInterfaceName},
		},
		RestartPolicy: &containerPB.RestartPolicy{
			Name: "no",
		},
		ResourceLimit: &containerPB.ResourceLimit{
			CpuPrio:         0,
			MemoryLimit:     31528,
			MemorySoftLimit: 31528,
		},
		SecurityConfig: &containerPB.SecurityConfig{
			ProcProtection: &securityPB.ProcProtection{
				ProtectionType: 1,
			},
			NprocProtection: &securityPB.ProcProtection{
				ProtectionType: 2,
			},
			NetworkRule: &securityPB.NetworkRuleList{
				Rules: []*securityPB.NetworkRule{
					{Protocols: []string{"tcp"}},
				},
			},
		},
	}

	createRequest := &containerPB.CreateRequest{
		NodeId:  nodeInfo.ID,
		Configs: containerConfig,
	}

	containerServer := &internal.ContainerServer{}
	_, err = containerServer.Create(ctx_, createRequest)
	if err != nil {
		logrus.Error(err)
		return 4, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) StartContainerV3(session_id string, cid string) (string, error) {
	nodeIP := db.SessionManagerGetNodeIP(session_id)
	var containerName *string
	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(*nodeIP)
	if err != nil {
		logrus.Error("Failed to get agent connection, because ", err)
		return ResponseFailed("Failed to get agent connection"), nil
	}
	cli := containerPB.NewContainerClient(conn)
	containerListReply, err := cli.List(ctx_, &containerPB.ListRequest{
		ListAll: true,
	})
	if err != nil {
		logrus.Error("Failed to get containers ", err)
		return ResponseFailed("Failed to get containers"), nil
	}
	for _, containerInfo := range containerListReply.Containers {
		if containerInfo.Info.Id != cid {
			continue
		}
		containerName = &containerInfo.Info.Name
	}
	if containerName == nil {
		logrus.Error("Failed to get containerName from containerID")
		return ResponseFailed("Cannot found Container"), nil
	}
	code, _ := h.startContainerInternal(*nodeIP, *containerName)
	return Response2String(code), nil
}

func (h *KsScmcHandler) StartContainer(nodeName string, name string) (string, error) {
	code, _ := h.startContainerInternal(nodeName, name)
	return Response2String(code), nil
}

func (h *KsScmcHandler) startContainerInternal(nodeNameorip string, containerName string) (int32, error) {
	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}
	cli := containerPB.NewContainerClient(conn)

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	containerId, err := GetContainerId(cli, containerName, ctx_)
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}

	// 启动容器
	request := containerPB.StartRequest{
		Ids: []*containerPB.ContainerIdList{
			{
				ContainerIds: []string{containerId},
			},
		},
	}

	_, err = cli.Start(ctx_, &request)
	if err != nil {
		logrus.Error(err)
		return 4, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) StopContainer(nodeName string, name string) (string, error) {
	code, _ := h.stopContainerInternal(nodeName, name)
	return Response2String(code), nil
}

func (h *KsScmcHandler) RestartContainer(nodeName string, name string) (string, error) {
	h.stopContainerInternal(nodeName, name)
	code, _ := h.startContainerInternal(nodeName, name)
	return Response2String(code), nil
}

func (h *KsScmcHandler) StopContainerV3(session_id string, cid string) (string, error) {
	nodeIP := db.SessionManagerGetNodeIP(session_id)
	var containerName *string
	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(*nodeIP)
	if err != nil {
		logrus.Error("Failed to get agent connection, because ", err)
		return ResponseFailed("Failed to get agent connection"), nil
	}
	cli := containerPB.NewContainerClient(conn)
	containerListReply, err := cli.List(ctx_, &containerPB.ListRequest{
		ListAll: true,
	})
	if err != nil {
		logrus.Error("Failed to get containers ", err)
		return ResponseFailed("Failed to get containers"), nil
	}
	for _, containerInfo := range containerListReply.Containers {
		if containerInfo.Info.Id != cid {
			continue
		}
		containerName = &containerInfo.Info.Name
	}
	if containerName == nil {
		logrus.Error("Failed to get containerName from containerID")
		return ResponseFailed("Cannot found Container"), nil
	}
	code, _ := h.stopContainerInternal(*nodeIP, *containerName)
	return Response2String(code), nil
}

func (h *KsScmcHandler) stopContainerInternal(nodeNameorip string, containerName string) (int32, error) {
	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}

	cli := containerPB.NewContainerClient(conn)
	containerId, err := GetContainerId(cli, containerName, ctx_)
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}

	// 停止容器
	request := containerPB.StopRequest{
		Ids: []*containerPB.ContainerIdList{
			{
				ContainerIds: []string{containerId},
			},
		},
	}

	_, err = cli.Stop(ctx_, &request)
	if err != nil {
		logrus.Error(err)
		return 4, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) UninstallContainer(nodeName string, name string) (string, error) {
	code, _ := h.uninstallContainerInternal(nodeName, name)
	return Response2String(code), nil
}

func (h *KsScmcHandler) uninstallContainerInternal(nodeNameorip string, containerName string) (int32, error) {
	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}

	cli := containerPB.NewContainerClient(conn)

	containerId, err := GetContainerId(cli, containerName, ctx_)
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}

	// 停止容器
	stopRequest := &containerPB.StopRequest{
		Ids: []*containerPB.ContainerIdList{
			{
				ContainerIds: []string{containerId},
			},
		},
	}

	_, err = cli.Stop(ctx_, stopRequest)
	if err != nil {
		logrus.Error(err)
		return 4, nil
	}

	removeRequest := &containerPB.RemoveRequest{
		Ids: []*containerPB.ContainerIdList{
			{
				ContainerIds: []string{containerId},
			},
		},
	}

	_, err = cli.Remove(ctx_, removeRequest)
	if err != nil {
		logrus.Error(err)
		return 5, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) GetContainerStatus(nodeNameorip string, containerName string) (int32, error) {
	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}

	cli := containerPB.NewContainerClient(conn)
	r, err := cli.List(ctx_, &containerPB.ListRequest{})
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}

	var containerInfo *containerPB.ContainerInfo
	for i := range r.Containers {
		if r.Containers[i].Info.Name == containerName {
			containerInfo = r.Containers[i].Info
		}
	}

	if containerInfo == nil {
		logrus.Error(err)
		return 4, nil
	}

	if containerInfo.State != "running" {
		logrus.Error(err)
		return 5, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) GetContainerMetrics(nodeNameorip string, containerName string) (*ksscmc.GetContainerMetricsResponse, error) {
	containerMetricResponse := &ksscmc.ContainerMetric{}
	response := &ksscmc.GetContainerMetricsResponse{
		ContainerMetric: containerMetricResponse,
		RetCode:         1, // 成功码
	}

	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return response, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return response, nil
	}

	cli := containerPB.NewContainerClient(conn)
	r, err := cli.List(ctx_, &containerPB.ListRequest{})
	if err != nil {
		logrus.Error(err)
		return response, nil
	}

	var containerInfo *containerPB.ContainerInfo
	for i := range r.Containers {
		if r.Containers[i].Info.Name == containerName {
			containerInfo = r.Containers[i].Info
		}
	}

	if containerInfo == nil {
		logrus.Error(err)
		return response, nil
	}

	ContainerMetric := &ksscmc.ContainerMetric{
		ContainerName:   containerInfo.Name,
		ContainerID:     containerInfo.Id,
		NodeName:        nodeInfo.Name,
		ContainerStatus: 1,
	}

	if containerInfo.State == "running" {
		ContainerMetric.ContainerStatus = 0
	}

	if containerInfo.ResourceStat.CpuStat != nil {
		ContainerMetric.CPUUsage = containerInfo.ResourceStat.CpuStat.CoreUsed
	}

	if containerInfo.ResourceStat.MemStat != nil {
		ContainerMetric.MemUsage = int32(containerInfo.ResourceStat.MemStat.Used)
	}

	if containerInfo.ResourceStat.DiskStat != nil {
		ContainerMetric.DiskUsage = containerInfo.ResourceStat.DiskStat.Used
	}

	if containerInfo.ResourceStat.NetStat != nil {
		ContainerMetric.NetUpload = containerInfo.ResourceStat.NetStat.Tx
		ContainerMetric.NetDownload = containerInfo.ResourceStat.NetStat.Rx
	}

	response.ContainerMetric = ContainerMetric
	response.RetCode = 0
	return response, nil
}

func (h *KsScmcHandler) GetContainerImageVers(nodeNameorip string, name string) (r string, err error) {
	res, _ := h.GetImageVer4Container(nodeNameorip, name)
	retData := make(map[string]interface{})
	retData["status"] = res.RetCode
	retData["message"] = "failed"
	retData["image"] = ""
	retData["c_ver"] = ""
	retData["vers"] = ""
	if res.RetCode == 0 {
		retData["message"] = "success"
		retData["image"] = res.ContainerImage.ImageName
		retData["c_ver"] = res.ContainerImage.InuseVersion
		retData["vers"] = []string{
			res.ContainerImage.InuseVersion,
		}
	}
	jsonData, err := json.Marshal(retData)
	if err != nil {
		logrus.Error(err)
	}
	return string(jsonData), nil
	// return fmt.Sprintf("{\"image_name\":\"%s\",\"inuse_version\":\"%s\"}", res.ContainerImage.ImageName, res.ContainerImage.InuseVersion), nil
}

func (h *KsScmcHandler) GetImageVer4Container(nodeNameorip string, containerName string) (*ksscmc.GetImageVer4ContainerResponse, error) {
	response := &ksscmc.GetImageVer4ContainerResponse{
		ContainerImage: &ksscmc.ContainerImage{},
		RetCode:        1, // 成功码
	}

	nodeInfo, err := GetNodeId(nodeNameorip)
	if err != nil {
		logrus.Error(err)
		return response, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return response, nil
	}

	cli := containerPB.NewContainerClient(conn)
	r, err := cli.List(ctx_, &containerPB.ListRequest{})
	if err != nil {
		logrus.Error(err)
		return response, nil
	}

	var containerInfo *containerPB.ContainerInfo
	for i := range r.Containers {
		if r.Containers[i].Info.Name == containerName {
			containerInfo = r.Containers[i].Info
		}
	}

	if containerInfo == nil {
		logrus.Errorf("Failed to find container: %s", containerName)
		return response, nil
	}

	imageInfo := strings.Split(containerInfo.Image, ":")
	containerImage := &ksscmc.ContainerImage{
		ImageName:    imageInfo[0],
		InuseVersion: imageInfo[1],
	}

	response.ContainerImage = containerImage
	response.RetCode = 0
	return response, nil
}

func (h *KsScmcHandler) GetContainer(nodeName string, containerName string) (int32, error) {
	nodeInfo, err := GetNodeId(nodeName)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}

	cli := containerPB.NewContainerClient(conn)
	r, err := cli.List(ctx_, &containerPB.ListRequest{})
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}

	var containerInfo *containerPB.ContainerInfo
	for i := range r.Containers {
		if r.Containers[i].Info.Name == containerName {
			containerInfo = r.Containers[i].Info
		}
	}

	if containerInfo == nil {
		logrus.Error(err)
		return 4, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) UpdateContainer(nodeName string, containerName string, newVer string) (string, error) {
	code, _ := h.updateContainerInternal(nodeName, containerName, newVer)
	return Response2String(code), nil
}

func (h *KsScmcHandler) updateContainerInternal(nodeName string, containerName string, newVer string) (int32, error) {
	nodeInfo, err := GetNodeId(nodeName)
	if err != nil {
		logrus.Error(err)
		return 1, nil
	}

	ctx_, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	conn, err := internal.GetAgentConn(nodeInfo.Address)
	if err != nil {
		logrus.Error(err)
		return 2, nil
	}

	cli := containerPB.NewContainerClient(conn)
	r, err := cli.List(ctx_, &containerPB.ListRequest{})
	if err != nil {
		logrus.Error(err)
		return 3, nil
	}

	var containerInfo *containerPB.ContainerInfo
	for i := range r.Containers {
		if r.Containers[i].Info.Name == containerName {
			containerInfo = r.Containers[i].Info
		}
	}

	if containerInfo == nil {
		logrus.Error(err)
		return 4, nil
	}

	// inspect
	inspectReply, err := cli.Inspect(ctx_, &containerPB.InspectRequest{
		NodeId:      nodeInfo.ID,
		ContainerId: containerInfo.Id,
	})
	if err != nil {
		logrus.Error(err)
		return 5, nil
	}

	// stop container
	stopRequest := &containerPB.StopRequest{
		Ids: []*containerPB.ContainerIdList{
			{
				ContainerIds: []string{containerInfo.Id},
			},
		},
	}

	_, err = cli.Stop(ctx_, stopRequest)
	if err != nil {
		logrus.Error(err)
		return 6, nil
	}

	// remove container
	removeRequest := &containerPB.RemoveRequest{
		Ids: []*containerPB.ContainerIdList{
			{
				ContainerIds: []string{containerInfo.Id},
			},
		},
	}
	_, err = cli.Remove(ctx_, removeRequest)
	if err != nil {
		logrus.Error(err)
		return 7, nil
	}

	// create container
	oldImage := inspectReply.Configs.Image
	imageArr := strings.Split(oldImage, ":")
	inspectReply.Configs.Image = imageArr[0] + ":" + newVer
	createRequest := &containerPB.CreateRequest{
		NodeId:  nodeInfo.ID,
		Configs: inspectReply.Configs,
	}

	containerServer := &internal.ContainerServer{}
	_, err = containerServer.Create(ctx_, createRequest)
	if err != nil {
		logrus.Error(err)
		return 8, nil
	}

	return 0, nil
}

func (h *KsScmcHandler) GetAlarmList(nodeName string) (string, error) {
	alarmList := AlarmResponse{
		Status:  1,
		Message: "failed",
		CAlarms: []CAlarm{},
		HAlarms: []HAlarm{},
	}
	alarmListJson, _ := json.Marshal(alarmList)
	nodeInfo, err := GetNodeId(nodeName)
	if err != nil {
		logrus.Error(err)
		return string(alarmListJson), nil
	}
	// 容器告警 未读
	containerAlarm, err := db.GetUnreadWarnLog(50, 0, nodeInfo.ID, 2)
	if err != nil {
		return string(alarmListJson), nil
	}
	var readContainerAlarm, readNodeAlarm []*db.WarnLog
	if len(containerAlarm) < 50 {
		readSize := 50 - len(containerAlarm)
		readContainerAlarm, err = db.GetUnreadWarnLog(readSize, 1, nodeInfo.ID, 2)
		if err != nil {
			return string(alarmListJson), nil
		}
	}
	containerAlarm = append(containerAlarm, readContainerAlarm...)
	// 节点告警
	nodeAlarm, err := db.GetUnreadWarnLog(50, 0, nodeInfo.ID, 1)
	if err != nil {
		return string(alarmListJson), nil
	}
	if len(nodeAlarm) < 50 {
		nodeReadSize := 50 - len(nodeAlarm)
		readNodeAlarm, err = db.GetUnreadWarnLog(nodeReadSize, 1, nodeInfo.ID, 1)
		if err != nil {
			return string(alarmListJson), nil
		}
	}
	nodeAlarm = append(nodeAlarm, readNodeAlarm...)
	var hAlarms []HAlarm
	var cAlarms []CAlarm
	for _, item := range containerAlarm {
		t := time.Unix(item.CreatedAt, 0)
		cAlarm := CAlarm{
			ID:      item.ID,
			Status:  boolToInt(item.HaveRead) ^ 1,
			Message: item.Detail,
			CTime:   t.Format("2006-01-02 15:04:05"),
			CName:   item.ContainerName,
		}
		cAlarms = append(cAlarms, cAlarm)
	}
	for _, h := range nodeAlarm {
		t := time.Unix(h.CreatedAt, 0)
		hAlarm := HAlarm{
			ID:      h.ID,
			Status:  boolToInt(h.HaveRead) ^ 1,
			Message: h.Detail,
			CTime:   t.Format("2006-01-02 15:04:05"),
		}
		hAlarms = append(hAlarms, hAlarm)
	}
	alarmList.Status = 0
	alarmList.Message = "success"
	alarmList.HAlarms = hAlarms
	alarmList.CAlarms = cAlarms
	alarmListJson, _ = json.Marshal(alarmList)
	return string(alarmListJson), nil
}

func (h *KsScmcHandler) GetAllNodeList() (*ksscmc.GetAllNodeListResponse, error) {
	response := &ksscmc.GetAllNodeListResponse{
		Nodelist: []*ksscmc.NodeStatus{},
		RetCode:  1, // 成功码
	}

	nodes, err := db.ListNodes()
	if err != nil {
