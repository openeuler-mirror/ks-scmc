// +build !linux

package kysec

import (
	"fmt"
	"sync/atomic"

	log "github.com/sirupsen/logrus"
)

var auditLogStarted uint32

func GetAuditLog() {
	if !atomic.CompareAndSwapUint32(&auditLogStarted, 0, 1) {
		log.Warnf("GetAuditLog already started, ignore duplicate call")
		return
	}
	log.Warnf("GetAuditLog: /dev/ksimc is only supported on linux, skipping")
}

func UpdateNprocProtection(containerId string, enable bool, addfilePath []string, delfilePath []string) error {
	return fmt.Errorf("ksimc: linux only")
}

func UpdateWhiteList(containerId string, enable bool, add []string, del []string) error {
	return fmt.Errorf("ksimc: linux only")
}

func UpdateProcList(containerId string, enable bool, add []ProcListEntry, del []ProcListEntry, clear bool) error {
	return fmt.Errorf("ksimc: linux only")
}

func CleanWhiteList(containerId string) error {
	return fmt.Errorf("ksimc: linux only")
}

func UpdateFileAccess(containerId string, enable bool, addfilePath []string, delfilePath []string) error {
	return fmt.Errorf("ksimc: linux only")
}

func CleanFileAccess(containerId string) error {
	return fmt.Errorf("ksimc: linux only")
}

func CleanNProcRule(containerId string) error {
	return fmt.Errorf("ksimc: linux only")
}

func CleanProcList(containerId string) error {
	return fmt.Errorf("ksimc: linux only")
}

func CleanAll(containerID string, force bool) error {
	return fmt.Errorf("ksimc: linux only")
}
