package tasks

import (
	"strconv"
	"time"

	log "github.com/sirupsen/logrus"

	"scmc/model/db"
)

// CleanAuditRuntimeMappings 按与 runtime_logs 相同的 saveLogDays 物理清理审计映射表中已软删过期行。
type CleanAuditRuntimeMappings struct{}

func (i *CleanAuditRuntimeMappings) Interval() time.Duration {
	return time.Minute
}

func (i *CleanAuditRuntimeMappings) RunAtInit() bool {
	return true
}

func (i *CleanAuditRuntimeMappings) Run() {
	value, err := db.GetLog("saveLogDays")
	if err != nil {
		log.Warnf("CleanAuditRuntimeMappings err=%v", err)
		return
	}
