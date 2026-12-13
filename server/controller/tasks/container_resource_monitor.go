package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"scmc/common"
	"scmc/model/db"
	"scmc/model/docker"
	"scmc/model/litedb"
	"scmc/model/warnlog"
	"scmc/rpc/pb/container"
	"scmc/rpc/pb/logging"
	"scmc/server/controller/internal"
