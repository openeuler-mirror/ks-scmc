package tasks

import (
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"

	"scmc/common"
	"scmc/common/aes"
)

type MacvlanMonitor struct{}

func (c *MacvlanMonitor) Interval() time.Duration {
	return 3 * time.Second
}
