package internal

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	client "github.com/influxdata/influxdb1-client/v2"
	log "github.com/sirupsen/logrus"

	"scmc/common"
	pb "scmc/rpc/pb/container"
)

const (
	megaBytes       = 1 << 20
	dockerMegaByets = int(1e6)

	// influxNetMachineTagValue filters rx_bytes/tx_bytes to controller-written series (must match cadvisor_net_all_influx task).
	influxNetMachineTagValue = "ks-scmc-controller-collection"
)

func cpuQuery(interval uint) string {
	division := time.Minute * time.Duration(interval)
	f := `SELECT non_negative_difference(mean("value"))  / %d FROM "cpu_usage_total"
	WHERE ("container_name" = $container) AND time >= $start and time <= $end
	GROUP BY time($interval) fill(previous)`
	return fmt.Sprintf(f, division)
}

func memQuery() string {
	f := `SELECT max("value") / %d FROM "memory_working_set"
	WHERE ("container_name" = $container) AND time >= $start and time <= $end
	GROUP BY time($interval) fill(0)`
	return fmt.Sprintf(f, megaBytes)
}

func diskQuery() string {
	f := `SELECT max("value") / %d FROM "fs_usage_scmc"
	WHERE ("container_name" = $container) AND time >= $start and time <= $end
	GROUP BY time($interval) fill(previous)`
	return fmt.Sprintf(f, dockerMegaByets)
}

func rxQuery() string {
	f := `SELECT non_negative_difference(mean("value")) / %d FROM "rx_bytes"
	WHERE ("container_name" = $container) AND ("machine" = $net_machine) AND time >= $start and time <= $end
	GROUP BY time($interval) fill(previous)`
	return fmt.Sprintf(f, megaBytes)
}

func txQuery() string {
	f := `SELECT non_negative_difference(mean("value")) / %d FROM "tx_bytes"
	WHERE ("container_name" = $container) AND ("machine" = $net_machine) AND time >= $start and time <= $end
	GROUP BY time($interval) fill(previous)`
	return fmt.Sprintf(f, megaBytes)
}

func cpuMaxQuery() string {
	f := `SELECT max(non_negative_difference) FROM (
	SELECT non_negative_difference(mean("value")) / 10000000000 FROM "cpu_usage_total"
	WHERE ("container_name" = '/') AND time >= $start and time <= $end
	GROUP BY time(10s) fill(previous));`
	return f
}

func diskMaxQuery() string {
	f := `SELECT max(value) / 1048576 FROM "fs_usage"
	WHERE ("container_name" = '/') AND time >= $start and time <= $end;`
	return f
}

func memMaxQuery() string {
	f := `SELECT max(value) / 1048576 FROM "memory_working_set"
	WHERE ("container_name" = '/') AND time >= $start and time <= $end;`
	return f
}

func influxdbQueryNodeMax(start, end int64) ([3]float64, error) {
	var data [3]float64

	password, err := common.Config.InfluxDB.DecryptPassword()
	if err != nil {
		log.Warnf("Decrypt influxdb password error=%v", err)
		return data, err
	}

	cli, err := client.NewHTTPClient(client.HTTPConfig{
		Addr:     "http://" + common.Config.InfluxDB.Addr,
		Username: common.Config.InfluxDB.Username,
		Password: password,
	})
	if err != nil {
		log.Warnf("Get influxdb client error=%v", err)
		return data, err
	}
	log.Infof("get influxdb client success")

	defer cli.Close()

	queries := strings.Join([]string{
		cpuMaxQuery(),
		memMaxQuery(),
		diskMaxQuery(),
	}, " ")

	q := client.NewQueryWithParameters(queries, "cadvisor", "s", client.Params{
		"start": client.TimeValue(time.Unix(start, 0)),
		"end":   client.TimeValue(time.Unix(end, 0)),
	})

	response, err := cli.Query(q)
	if err != nil {
		log.Warnf("influxdb query error=%v", err)
		return data, err
	} else if response.Error() != nil {
		log.Warnf("influxdb query error=%v", response.Error())
		return data, response.Error()
	}

	for i, r := range response.Results {
		if len(data) <= i {
			break
		}

		for _, s := range r.Series {
			for _, v := range s.Values {
				n, ok := v[1].(json.Number)
				if ok {
					data[i], _ = n.Float64()
				}
			}
		}
	}

	log.Debugf("in time [%v-%v], max used: %v", start, end, data)
	return data, nil
}

func influxdbQuery(start, end int64, interval uint, containerName string) (*pb.MonitorHistoryReply, error) {
	password, err := common.Config.InfluxDB.DecryptPassword()
	if err != nil {
		log.Warnf("Decrypt influxdb password error=%v", err)
		return nil, err
	}

	cli, err := client.NewHTTPClient(client.HTTPConfig{
		Addr:     "http://" + common.Config.InfluxDB.Addr,
		Username: common.Config.InfluxDB.Username,
		Password: password,
	})
	if err != nil {
		log.Warnf("Get influxdb client error=%v", err)
		return nil, err
	}

	log.Infof("get influxdb client success")
	defer cli.Close()

	queries := strings.Join([]string{
		cpuQuery(uint(interval)),
		memQuery(),
		diskQuery(),
		rxQuery(),
		txQuery(),
	}, ";")

	q := client.NewQueryWithParameters(queries, "cadvisor", "s", client.Params{
		"container":   client.StringValue(containerName),
		"net_machine": client.StringValue(influxNetMachineTagValue),
		"start":       client.TimeValue(time.Unix(start, 0)),
		"end":         client.TimeValue(time.Unix(end, 0)),
		"interval":    client.DurationValue(time.Minute * time.Duration(interval)),
	})

	response, err := cli.Query(q)
	if err != nil {
		log.Warnf("influxdb query error=%v", err)
		return nil, err
	} else if response.Error() != nil {
		log.Warnf("influxdb query error=%v", response.Error())
		return nil, response.Error()
	}

	var reply pb.MonitorHistoryReply
	hooks := []*[]*pb.MonitorSample{
		&reply.CpuUsage,
		&reply.MemoryUsage,
		&reply.DiskUsage,
		&reply.NetRx,
		&reply.NetTx,
	}

	for i, r := range response.Results {
		if len(hooks) >= i+1 {
			var list []*pb.MonitorSample
			for _, s := range r.Series {
				for _, v := range s.Values {
					ts, _ := v[0].(json.Number).Int64()
					val := 0.0
					n, ok := v[1].(json.Number)
					if ok {
						val, _ = n.Float64()
					}
					list = append(list, &pb.MonitorSample{
						Timestamp: ts,
						Value:     val,
					})
				}
			}
			*hooks[i] = list
		}
	}
	return &reply, nil
}
