package tasks

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"scmc/model/docker"
	"scmc/model/litedb"
	"scmc/server/agent/internal"
)

// DiskResizeTask 磁盘调整任务执行器
type DiskResizeTask struct {
	runningTasks map[string]bool // 正在执行的任务，key 为 containerID
	mu           sync.Mutex
}

// NewDiskResizeTask 创建新的磁盘调整任务执行器
func NewDiskResizeTask() *DiskResizeTask {
	return &DiskResizeTask{
		runningTasks: make(map[string]bool),
	}
}

func (d *DiskResizeTask) Interval() time.Duration {
	return 1 * time.Second // 每 10 秒检查一次
}

func (d *DiskResizeTask) RunAtInit() bool {
	return true // 启动时立即执行一次
}

func (d *DiskResizeTask) Run() {
	d.processPendingTasks()
}

// processPendingTasks 处理待执行和执行中的任务
func (d *DiskResizeTask) processPendingTasks() {
	tasks, err := litedb.GetPendingDiskResizeTasks()
	if err != nil {
		log.Warnf("Failed to get pending disk resize tasks: %v", err)
		return
	}

	for _, task := range tasks {
		// 检查是否已经在执行
		d.mu.Lock()
		if d.runningTasks[task.ContainerID] {
			d.mu.Unlock()
			continue
		}
		d.runningTasks[task.ContainerID] = true
		d.mu.Unlock()

		// 异步执行任务
		go d.executeTask(task)
	}
}

// executeTask 执行单个磁盘调整任务
func (d *DiskResizeTask) executeTask(task *litedb.DiskResizeTask) {
	defer func() {
		d.mu.Lock()
		delete(d.runningTasks, task.ContainerID)
		d.mu.Unlock()
	}()

	// 如果任务状态是 pending，更新为 running
	// 如果已经是 running（进程重启的情况），继续执行
	if task.Status == litedb.DiskResizeTaskStatusPending {
		if err := litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusRunning, ""); err != nil {
			log.Errorf("Failed to update disk resize task status: taskID=%d err=%v", task.ID, err)
			return
		}
		log.Infof("Starting disk resize task: container=%s newSize=%.2fMB", task.ContainerID, task.NewSizeMB)
	} else if task.Status == litedb.DiskResizeTaskStatusRunning {
		log.Infof("Resuming disk resize task: container=%s newSize=%.2fMB", task.ContainerID, task.NewSizeMB)
	}

	// 检查容器状态，确保容器已停止
	cli, err := docker.Client()
	if err != nil {
		errMsg := fmt.Sprintf("获取 Docker 客户端失败: %v", err)
		log.Errorf("Failed to get Docker client: %v", err)
		litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusFailed, errMsg)
		return
	}

	info, err := cli.ContainerInspect(context.Background(), task.ContainerID)
	if err != nil {
		errMsg := fmt.Sprintf("获取容器信息失败: %v", err)
		log.Errorf("Failed to get container info: %v", err)
		litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusFailed, errMsg)
		return
	}

	if info.State != nil && info.State.Running {
		errMsg := "容器正在运行中，无法调整磁盘大小"
		log.Errorf("Container is running, cannot resize disk")
		litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusFailed, errMsg)
		return
	}

	// 检查底层文件系统可用空间
	imageFile := internal.GetUpperImageFilePath(task.ContainerID)
	availableMB, err := internal.CheckAvailableSpace(filepath.Dir(imageFile), task.NewSizeMB)
	if err != nil {
		errMsg := err.Error()
		log.Errorf("Failed to check underlying filesystem space: %v", err)
		litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusFailed, errMsg)
		return
	}
	log.Infof("Underlying filesystem available space: %.2f MB, required: %.2f MB", availableMB, task.NewSizeMB)

	// 执行磁盘调整
	if err := internal.UpdateContainerDiskLimit(task.ContainerID, task.NewSizeMB); err != nil {
		errMsg := err.Error()
		log.Errorf("Failed to resize disk: %v", err)
		litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusFailed, errMsg)
		return
	}

	// 更新数据库中的磁盘限制值
	outCfg, err := litedb.GetContainerOutConfig(task.ContainerID)
	if err == nil {
		outCfg.Config.DiskLimit = task.NewSizeMB
		if err := litedb.UpdateContainerOutConfig(outCfg); err != nil {
			log.Warnf("Failed to update disk limit in database: container=%s err=%v", task.ContainerID, err)
		}
	}

	// 更新任务状态为已完成
	if err := litedb.UpdateDiskResizeTaskStatus(task.ID, litedb.DiskResizeTaskStatusCompleted, ""); err != nil {
		log.Errorf("Failed to update disk resize task status: taskID=%d err=%v", task.ID, err)
		return
	}

	log.Infof("Disk resize task completed: container=%s newSize=%.2fMB", task.ContainerID, task.NewSizeMB)

	// 删除已完成的任务
	if err := litedb.DeleteDiskResizeTask(task.ID); err != nil {
		log.Warnf("Failed to delete completed task: taskID=%d err=%v", task.ID, err)
	}
}
