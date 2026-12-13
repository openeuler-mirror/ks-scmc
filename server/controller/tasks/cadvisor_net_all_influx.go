package tasks

import (
	"context"
	"strings"
	"sync"
	"time"

	v1 "github.com/google/cadvisor/info/v1"
	client "github.com/influxdata/influxdb1-client/v2"
	log "github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/common/cadvisorclient"
)

const influxDatabaseCadvisor = "cadvisor"
const machineName = "ks-scmc-controller-collection"

// cadvisorCollectTimeout must be >= http client timeout used for subcontainers bulk stats.
const cadvisorCollectTimeout = 130 * time.Second

type CadvisorNetAllInflux struct {
	cadvisorClient *cadvisorclient.CAdvisorMetricsClient
	machine        string

	influxMutex  sync.Mutex
	influxClient client.Client

	// collectSem ensures at most one collect+write runs at a time; ticks while busy are skipped (20s wall clock).
	collectSem     chan struct{}
	collectSemOnce sync.Once
}

type containerNetworkSample struct {
	ContainerName string
	Machine       string
	RxBytes       uint64
	TxBytes       uint64
	Timestamp     time.Time
}

func (t *CadvisorNetAllInflux) Interval() time.Duration {
	return 20 * time.Second
}

func (t *CadvisorNetAllInflux) RunAtInit() bool {
	return true
}

func (t *CadvisorNetAllInflux) Run() {
	t.collectSemOnce.Do(func() {
		t.collectSem = make(chan struct{}, 1)
	})

	select {
	case t.collectSem <- struct{}{}:
		go t.runCollectAndWriteAsync()
	default:
		log.Infof("Skipped cadvisor network collect because previous run is still in progress")
	}
}

func (t *CadvisorNetAllInflux) runCollectAndWriteAsync() {
	defer func() { <-t.collectSem }()

	samples, err := t.collectContainerNetworkSamples()
	if err != nil {
		log.Warnf("Cadvisor network collect failed: %v", err)
		return
	}
	if err := t.writeContainerNetworkSamples(samples); err != nil {
		log.Warnf("Cadvisor network sync failed: %v", err)
	}
}

func (t *CadvisorNetAllInflux) collectContainerNetworkSamples() ([]containerNetworkSample, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cadvisorCollectTimeout)
	defer cancel()

	if t.cadvisorClient == nil {
		t.cadvisorClient = cadvisorclient.NewCAdvisorMetricsClient()
	}

	containers, err := t.cadvisorClient.FetchContainerStatsOnce(ctx)
	if err != nil {
		return nil, err
	}

	samples := make([]containerNetworkSample, 0, len(containers))

	for _, info := range containers {
		if info == nil || len(info.Stats) == 0 {
			continue
		}

		lastStats := info.Stats[len(info.Stats)-1]
		if lastStats == nil {
			continue
		}

		rxBytes, txBytes := sumAllNetworkInterfaces(lastStats)
		timestamp := lastStats.Timestamp
		if timestamp.IsZero() {
			timestamp = time.Now()
		}
		samples = append(samples, containerNetworkSample{
			ContainerName: normalizeContainerName(info),
			Machine:       machineName,
			RxBytes:       rxBytes,
			TxBytes:       txBytes,
			Timestamp:     timestamp,
		})
	}

	return samples, nil
}

func (t *CadvisorNetAllInflux) writeContainerNetworkSamples(samples []containerNetworkSample) error {
	if len(samples) == 0 {
		log.Infof("Skipped influx write because sample list is empty")
		return nil
	}

	influxCli, err := t.getInfluxClient()
	if err != nil {
		return err
	}

	points, err := client.NewBatchPoints(client.BatchPointsConfig{
		Database:  influxDatabaseCadvisor,
		Precision: "s",
	})
	if err != nil {
		return err
	}

	for _, sample := range samples {
		tags := map[string]string{
			"container_name": sample.ContainerName,
			"machine":        sample.Machine,
		}

		rxPoint, err := client.NewPoint("rx_bytes", tags, map[string]interface{}{"value": int64(sample.RxBytes)}, sample.Timestamp)
		if err != nil {
			return err
		}
		txPoint, err := client.NewPoint("tx_bytes", tags, map[string]interface{}{"value": int64(sample.TxBytes)}, sample.Timestamp)
		if err != nil {
			return err
		}

		points.AddPoint(rxPoint)
		points.AddPoint(txPoint)
	}

	if err := influxCli.Write(points); err != nil {
		return err
	}

	return nil
}

func (t *CadvisorNetAllInflux) getInfluxClient() (client.Client, error) {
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

func normalizeContainerName(info *v1.ContainerInfo) string {
	if info == nil {
		return ""
	}
	name := strings.TrimSpace(info.Name)
	if name != "" {
		return name
	}
	if len(info.Aliases) == 0 {
		return ""
	}
	return strings.TrimSpace(info.Aliases[0])
}

func sumAllNetworkInterfaces(stats *v1.ContainerStats) (uint64, uint64) {
	if stats == nil {
		return 0, 0
	}

	var rxTotal uint64
	var txTotal uint64
	for _, iface := range stats.Network.Interfaces {
		rxTotal += iface.RxBytes
		txTotal += iface.TxBytes
	}
	return rxTotal, txTotal
}
