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
	NewSizeMB    float64              `gorm:"not null"`                          // 目标大小（MB）
	Status       DiskResizeTaskStatus `gorm:"not null;default:0;index"`          // 任务状态
	ErrorMessage string               `gorm:"type:text"`                         // 错误信息（如果失败）
	CreatedAt    int64                `gorm:"autoCreateTime"`                    // 创建时间
	UpdatedAt    int64                `gorm:"autoUpdateTime"`                    // 更新时间
	StartedAt    int64                `gorm:"default:0"`                         // 开始执行时间
	CompletedAt  int64                `gorm:"default:0"`                         // 完成时间
}

func (DiskResizeTask) TableName() string {
	return "disk_resize_tasks"
}

// CreateDiskResizeTask 创建磁盘调整任务
// 对于同一个容器，只保留最近的一个任务，删除该容器的其他旧任务（除了当前正在运行或待执行的）
func CreateDiskResizeTask(task *DiskResizeTask) error {
	if task == nil {
		return nil
	}

	db, err := getConn()
	if err != nil {
		return err
	}

	// 检查是否有正在运行或待执行的任务
	var existingTask DiskResizeTask
	result := db.Where("container_id = ? AND status IN ?", task.ContainerID, []int{
		int(DiskResizeTaskStatusRunning),
		int(DiskResizeTaskStatusPending),
	}).First(&existingTask)
	if result.Error == nil {
		// 有正在运行或待执行的任务，不创建新任务，返回错误
		return fmt.Errorf("容器已有正在执行或待执行的磁盘调整任务，请等待完成后再创建新任务")
	}

	// 使用事务确保原子性
	tx := db.Begin()
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	// 删除该容器的所有旧任务（已完成、失败）
	result = tx.Where("container_id = ? AND status IN ?", task.ContainerID, []int{
		int(DiskResizeTaskStatusCompleted),
		int(DiskResizeTaskStatusFailed),
	}).Delete(&DiskResizeTask{})
	if result.Error != nil {
		tx.Rollback()
		log.Errorf("Failed to delete old disk resize tasks: %v", result.Error)
		return result.Error
	}

	// 创建新任务
	result = tx.Create(task)
	if result.Error != nil {
		tx.Rollback()
		log.Errorf("Failed to create disk resize task: %v", result.Error)
		return result.Error
	}

	if err := tx.Commit().Error; err != nil {
		log.Errorf("Failed to commit transaction: %v", err)
		return err
	}

	log.Infof("Created disk resize task: container=%s newSize=%.2fMB", task.ContainerID, task.NewSizeMB)
	return nil
}

// GetDiskResizeTask 获取磁盘调整任务
func GetDiskResizeTask(containerID string) (*DiskResizeTask, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var task DiskResizeTask
	result := db.Where("container_id = ?", containerID).
		Order("created_at DESC").
		First(&task)
	if result.Error != nil {
		return nil, result.Error
	}

	return &task, nil
}

// GetPendingDiskResizeTasks 获取所有待执行和执行中的磁盘调整任务
func GetPendingDiskResizeTasks() ([]*DiskResizeTask, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var tasks []*DiskResizeTask
	result := db.Where("status IN ?", []int{
		int(DiskResizeTaskStatusPending),
		int(DiskResizeTaskStatusRunning),
	}).
		Order("created_at ASC").
		Find(&tasks)
	if result.Error != nil {
		return nil, result.Error
	}

	return tasks, nil
}

// UpdateDiskResizeTaskStatus 更新任务状态
func UpdateDiskResizeTaskStatus(taskID int64, status DiskResizeTaskStatus, errorMsg string) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	updates := map[string]interface{}{
		"status": int(status),
	}
	if status == DiskResizeTaskStatusRunning {
		updates["started_at"] = time.Now().Unix()
	} else if status == DiskResizeTaskStatusCompleted || status == DiskResizeTaskStatusFailed {
		updates["completed_at"] = time.Now().Unix()
	}
	if errorMsg != "" {
		updates["error_message"] = errorMsg
	}

	result := db.Model(&DiskResizeTask{}).Where("id = ?", taskID).Updates(updates)
	if result.Error != nil {
		log.Errorf("Failed to update disk resize task status: taskID=%d status=%d err=%v", taskID, status, result.Error)
		return result.Error
	}

	return nil
}

// DeleteDiskResizeTask 删除任务（通常用于清理已完成的任务）
func DeleteDiskResizeTask(taskID int64) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	result := db.Delete(&DiskResizeTask{}, taskID)
	if result.Error != nil {
		log.Errorf("Failed to delete disk resize task: taskID=%d err=%v", taskID, result.Error)
		return result.Error
	}

	return nil
}

// DeleteDiskResizeTaskByContainerID 删除容器的所有磁盘调整任务
func DeleteDiskResizeTaskByContainerID(containerID string) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	result := db.Where("container_id = ?", containerID).Delete(&DiskResizeTask{})
	if result.Error != nil {
		log.Errorf("Failed to delete disk resize tasks by container: container=%s err=%v", containerID, result.Error)
		return result.Error
	}

	return nil
}

// DeleteCompletedTasksByContainer 删除指定容器的已完成任务
func DeleteCompletedTasksByContainer(containerID string) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	result := db.Where("container_id = ? AND status = ?", containerID, int(DiskResizeTaskStatusCompleted)).
		Delete(&DiskResizeTask{})
	if result.Error != nil {
		log.Errorf("Failed to delete completed tasks: container=%s err=%v", containerID, result.Error)
		return result.Error
	}

	return nil
}

// HasPendingDiskResizeTask 检查容器是否有待执行的磁盘调整任务
func HasPendingDiskResizeTask(containerID string) bool {
	db, err := getConn()
	if err != nil {
		return false
	}

	var count int64
	result := db.Model(&DiskResizeTask{}).
		Where("container_id = ? AND status IN ?", containerID, []int{
			int(DiskResizeTaskStatusPending),
			int(DiskResizeTaskStatusRunning),
		}).
		Count(&count)

	if result.Error != nil {
		log.Warnf("Failed to check disk resize task: container=%s err=%v", containerID, result.Error)
		return false
	}

	return count > 0
}
