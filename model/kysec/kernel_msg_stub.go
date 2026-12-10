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
