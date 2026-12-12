package internal

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	log "github.com/sirupsen/logrus"

	"scmc/model/docker"
)

const (
	upperImageBaseDir = "/var/lib/ks-scmc/upper-images"
)

