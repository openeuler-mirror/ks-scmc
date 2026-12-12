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
