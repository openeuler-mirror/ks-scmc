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
)

// DiskResizeTask 磁盘调整任务
type DiskResizeTask struct {
	ID           int64                `gorm:"primaryKey;not null"`
	ContainerID  string               `gorm:"uniqueIndex:idx_container_pending"` // 容器ID，与状态一起建立唯一索引
