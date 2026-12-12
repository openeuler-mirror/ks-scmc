package internal

import (
	"strings"
	"time"

	"github.com/google/cadvisor/client"
	v1 "github.com/google/cadvisor/info/v1"
	log "github.com/sirupsen/logrus"

	"scmc/common"
	pb "scmc/rpc/pb/container"
)

func cadvisorClient() (*client.Client, error) {
	cli, err := client.NewClient("http://" + common.Config.CAdvisor.Addr)
	if err != nil {
		log.Warnf("create cadvisor client %s: %v", "", err)
	}
	return cli, err
}

func calculateNetworkTraffic(stats *v1.ContainerStats) (rxBytes, txBytes uint64) {
	// 遍历所有网络接口
	for _, iface := range stats.Network.Interfaces {
		if strings.HasPrefix(iface.Name, "eth") { // 只统计 ethN 的网卡
			rxBytes += iface.RxBytes
			txBytes += iface.TxBytes
		}
	}

	return rxBytes, txBytes
}

/*
func calculateNetworkSpeed(prevStats *v1.ContainerStats, currentStats *v1.ContainerStats) (rxSpeed, txSpeed float64) {
	// 计算两次采样的字节增量
	prevRx, prevTx := calculateNetworkTraffic(prevStats)
	currentRx, currentTx := calculateNetworkTraffic(currentStats)

	rxBytesDelta := currentRx - prevRx
	txBytesDelta := currentTx - prevTx

	// 计算速率（假设时间间隔为秒）
	timeDelta := currentStats.Timestamp.Sub(prevStats.Timestamp).Seconds()
	rxRate := float64(rxBytesDelta) / timeDelta // 下行速率 (B/s)
	txRate := float64(txBytesDelta) / timeDelta // 上行速率 (B/s)

	return rxRate, txRate
}
// */

func getContainerStats() (map[string]*pb.ResourceStat, error) {
	cli, err := cadvisorClient()
	if err != nil {
		return nil, err
	}

	now := time.Now()
	request := v1.ContainerInfoRequest{
		Start: now.Add(-time.Second * 10),
		End:   now,
	}

	infos, err := cli.AllDockerContainers(&request)
	if err != nil {
		log.Warnf("get all container stats from cadvisor: %v", err)
		return nil, err
	}
	const megaBytes = 1024 * 1024
	m := make(map[string]*pb.ResourceStat)
	for _, info := range infos {
		var p *pb.ResourceStat
		var head, tail *v1.ContainerStats

		if len(info.Stats) > 0 {
			head, tail = info.Stats[0], info.Stats[len(info.Stats)-1]

			p = &pb.ResourceStat{
				MemStat: &pb.MemoryStat{
					Used: float64(tail.Memory.WorkingSet) / megaBytes,
				},
			}

			totalRx, totalTx := calculateNetworkTraffic(tail)
			netStat := &pb.NetworkStats{
				Rx: float64(totalRx) / megaBytes,
				Tx: float64(totalTx) / megaBytes,
			}

			if len(info.Stats) > 1 {
				duration := tail.Timestamp.Sub(head.Timestamp)
				cpuPercent := float64(tail.Cpu.Usage.Total-head.Cpu.Usage.Total) / float64(duration.Nanoseconds())
				p.CpuStat = &pb.CpuStat{
					CoreUsed: cpuPercent,
				}

				// 获取最新两个统计点（用于计算网络速率）
				// prevStat := info.Stats[len(info.Stats)-2]
				// currStat := info.Stats[len(info.Stats)-1]
				// rxRate, txRate := calculateNetworkSpeed(prevStat, currStat)
				// p.NetStat = &pb.NetworkStats{
				// 	Rx: rxRate,
				// 	Tx: txRate,
				// }

				// log.Warnf("cadvisor get Rx: %v Tx: %v (B/s)", rxRate, txRate)

			}
			p.NetStat = netStat
			m[info.Id] = p
		}
	}

	return m, nil
}
