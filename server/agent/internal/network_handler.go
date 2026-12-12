package internal

import (
	"bufio"
	"context"
	"fmt"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	log "github.com/sirupsen/logrus"
	"github.com/vishvananda/netlink"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/common/aes"
	"scmc/model/docker"
	"scmc/model/iptables"
	"scmc/rpc"
	pb "scmc/rpc/pb/network"
)

const (
	defaultContainerChain = "INPUT"
	defaultNodeChain      = "OUTPUT"
	defaultPolicy         = "ACCEPT"
)

const VirtualNicBase = "/sys/devices/virtual/net"

type NetworkServer struct {
