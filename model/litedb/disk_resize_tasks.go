package litedb

import (
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
)

// DiskResizeTaskStatus 磁盘调整任务状态
type DiskResizeTaskStatus int

const (
	DiskResizeTaskStatusPending   DiskResizeTaskStatus = 0 // 待执行
	DiskResizeTaskStatusRunning   DiskResizeTaskStatus = 1 // 执行中
	DiskResizeTaskStatusCompleted DiskResizeTaskStatus = 2 // 已完成
	DiskResizeTaskStatusFailed    DiskResizeTaskStatus = 3 // 失败
