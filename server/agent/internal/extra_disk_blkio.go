//go:build linux
// +build linux

package internal

import (
	"fmt"
	"math"
	"syscall"

	log "github.com/sirupsen/logrus"
