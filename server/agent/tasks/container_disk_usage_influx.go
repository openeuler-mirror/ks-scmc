package tasks

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/docker/docker/api/types"
	client "github.com/influxdata/influxdb1-client/v2"
	log "github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/model/docker"
	"scmc/model/litedb"
	"scmc/server/agent/internal"
)

const (
	influxDatabaseCadvisor  = "cadvisor"
	measurementFSUsageSCMC = "fs_usage_scmc"
)

// ContainerDiskUsageInfluxTask writes accurate container disk usage based on ks-scmc managed loop mounts.
// Interval is aligned with cAdvisor housekeeping (20s).
type ContainerDiskUsageInfluxTask struct {
	influxMutex  sync.Mutex
	influxClient client.Client

	collectSem     chan struct{}
	collectSemOnce sync.Once
}

func NewContainerDiskUsageInfluxTask() *ContainerDiskUsageInfluxTask {
	return &ContainerDiskUsageInfluxTask{}
}

func (t *ContainerDiskUsageInfluxTask) Interval() time.Duration { return 20 * time.Second }
func (t *ContainerDiskUsageInfluxTask) RunAtInit() bool         { return true }

func (t *ContainerDiskUsageInfluxTask) Run() {
	t.collectSemOnce.Do(func() { t.collectSem = make(chan struct{}, 1) })
	select {
	case t.collectSem <- struct{}{}:
		go t.runCollectAndWriteAsync()
	default:
		log.Infof("Skipped container disk collect because previous run is still in progress")
	}
}

func (t *ContainerDiskUsageInfluxTask) runCollectAndWriteAsync() {
	defer func() { <-t.collectSem }()

	cli, err := docker.ClientWithTimeout(5 * time.Second)
	if err != nil {
		log.Warnf("ContainerDiskUsageInfluxTask docker client: %v", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Only running containers are meaningful for disk usage curves.
	containers, err := cli.ContainerList(ctx, types.ContainerListOptions{All: false, Size: false})
	if err != nil {
		log.Warnf("ContainerDiskUsageInfluxTask ContainerList: %v", err)
		return
	}

	now := time.Now()
	points, err := client.NewBatchPoints(client.BatchPointsConfig{
		Database:  influxDatabaseCadvisor,
		Precision: "s",
	})
	if err != nil {
		log.Warnf("ContainerDiskUsageInfluxTask NewBatchPoints: %v", err)
		return
	}

	written := 0

	// Host disk usage (container_name = "/") so MonitorHistory for node can keep working.
	if total, used, e := statfsUsageBytes("/"); e == nil && total > 0 {
		tags := map[string]string{
			"container_name": "/",
			"machine":        "ks-scmc-agent-collection",
		}
		fields := map[string]interface{}{
			"value":       int64(used),
			"total_bytes": int64(total),
		}
		if p, err := client.NewPoint(measurementFSUsageSCMC, tags, fields, now); err == nil {
			points.AddPoint(p)
			written++
		} else {
			log.Warnf("ContainerDiskUsageInfluxTask NewPoint host: %v", err)
		}
	}

	for _, c := range containers {
		containerID := strings.TrimSpace(c.ID)
		if containerID == "" {
			continue
		}

		containerName := normalizeDockerContainerName(c.Names)
		if containerName == "" {
			// As a fallback, use short ID; keeps the point queryable for debugging.
			if len(containerID) > 12 {
				containerName = containerID[:12]
			} else {
				containerName = containerID
			}
		}

		usedBytes, totalBytes, err := collectManagedLoopDiskUsageBytes(containerID)
		if err != nil {
			log.Debugf("collectManagedLoopDiskUsageBytes container=%s name=%s err=%v", containerID, containerName, err)
			continue
		}
		if totalBytes <= 0 {
			continue
		}

		tags := map[string]string{
			"container_name": containerName,
			"machine":        "ks-scmc-agent-collection",
		}
		fields := map[string]interface{}{
			// keep field name "value" consistent with existing queries style
			"value":       int64(usedBytes),
			"total_bytes": int64(totalBytes),
		}

		p, err := client.NewPoint(measurementFSUsageSCMC, tags, fields, now)
		if err != nil {
			log.Warnf("ContainerDiskUsageInfluxTask NewPoint container=%s: %v", containerID, err)
			continue
		}
		points.AddPoint(p)
		written++
	}

	if written == 0 {
		return
	}

	influxCli, err := t.getInfluxClient()
	if err != nil {
		log.Warnf("ContainerDiskUsageInfluxTask getInfluxClient: %v", err)
		return
	}
	if err := influxCli.Write(points); err != nil {
		log.Warnf("ContainerDiskUsageInfluxTask influx write: %v", err)
	}
}

func (t *ContainerDiskUsageInfluxTask) getInfluxClient() (client.Client, error) {
	t.influxMutex.Lock()
	defer t.influxMutex.Unlock()

	if t.influxClient != nil {
		return t.influxClient, nil
	}
	password, err := common.Config.InfluxDB.DecryptPassword()
	if err != nil {
		return nil, err
	}
	cli, err := client.NewHTTPClient(client.HTTPConfig{
		Addr:     "http://" + strings.TrimSpace(common.Config.InfluxDB.Addr),
		Username: common.Config.InfluxDB.Username,
		Password: password,
		Timeout:  10 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	t.influxClient = cli
	return t.influxClient, nil
}

func normalizeDockerContainerName(names []string) string {
	// Mirror internal/container_helper.go containerName() logic: pick the main name (no link feature).
	for _, name := range names {
		name = strings.TrimSpace(name)
		if strings.HasPrefix(name, "/") {
			trim := name[1:]
			if trim != "" && len(strings.Split(trim, "/")) == 1 {
				return trim
			}
		}
	}
	return ""
}

func collectManagedLoopDiskUsageBytes(containerID string) (usedBytes uint64, totalBytes uint64, err error) {
	// Root disk: ks-scmc upper image mount point.
	rootMP := internal.GetUpperImageMountPoint(containerID)
	if t, u, e := statfsUsageBytes(rootMP); e == nil && t > 0 {
		totalBytes += t
		usedBytes += u
	}

	// Extra disks: read config to get UUID + disk list.
	cfg, cfgErr := litedb.GetContainerConfig(containerID)
	if cfgErr != nil || cfg == nil {
		// Root disk alone is acceptable.
		if totalBytes > 0 {
			return usedBytes, totalBytes, nil
		}
		if cfgErr != nil {
			return 0, 0, cfgErr
		}
		return 0, 0, fmt.Errorf("container config missing")
	}

	uuid := strings.TrimSpace(cfg.UUID)
	if uuid == "" {
		if totalBytes > 0 {
			return usedBytes, totalBytes, nil
		}
		return 0, 0, fmt.Errorf("container uuid empty")
	}

	outCfg, outErr := litedb.GetContainerOutConfig(containerID)
	if outErr != nil || outCfg == nil {
		// No extra disks recorded; accept root disk only.
		if totalBytes > 0 {
			return usedBytes, totalBytes, nil
		}
		if outErr != nil {
			return 0, 0, outErr
		}
		return 0, 0, fmt.Errorf("container out config missing")
	}

	for _, d := range outCfg.Config.Disks {
		mp := internal.GetExtraDiskMountPoint(uuid, d.Name)
		if t, u, e := statfsUsageBytes(mp); e == nil && t > 0 {
			totalBytes += t
			usedBytes += u
		}
	}

	if totalBytes <= 0 {
		return 0, 0, fmt.Errorf("no managed mounts available")
	}
	return usedBytes, totalBytes, nil
}

func statfsUsageBytes(path string) (total uint64, used uint64, err error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, 0, fmt.Errorf("empty path")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize)
	if bsize == 0 {
		bsize = 4096
	}
	total = st.Blocks * bsize
	// Align with `df` Used: used = Blocks - Bfree; Avail uses Bavail (reserved blocks excluded).
	used = (st.Blocks - st.Bfree) * bsize
	return total, used, nil
}

