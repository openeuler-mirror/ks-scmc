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
