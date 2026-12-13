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
