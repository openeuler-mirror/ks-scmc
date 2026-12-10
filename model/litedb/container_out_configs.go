/*
 * 保存一些 外部的配置信息
 */
package litedb

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"

	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// KyConfig 定义需要存储为JSON的配置结构
type KyConfig struct {
	DiskRbw int64  `json:"disk_rbw,omitempty"`
	DiskWbw int64  `json:"disk_wbw,omitempty"`
	AppRun  bool   `json:"app_run,omitempty"`
	IpcName string `json:"ipc_name,omitempty"`
	IpcID   string `json:"ipc_id,omitempty"`
	// 额外挂载磁盘（用于容器内部数据盘等场景）
	Disks []ContainerDiskConfig `json:"disks,omitempty"`
	// 磁盘大小限制，单位 MB，放在最后以兼容旧数据
	DiskLimit float64 `json:"disk_limit,omitempty"`
	// 同步扩容根盘/额外盘期间置位，用于 List/Inspect 展示 maintenance
	DiskResizeMaint bool `json:"disk_resize_maint,omitempty"`
	// 可以根据需要添加更多字段
}

type ContainerDiskConfig struct {
	Name       string  `json:"name,omitempty"`
	MountPoint string  `json:"mount_point,omitempty"`
	SizeMB     float64 `json:"size_mb,omitempty"`
	DiskRbw    int64   `json:"disk_rbw,omitempty"`
	DiskWbw    int64   `json:"disk_wbw,omitempty"`
}

// 实现GORM的Scanner接口，用于从数据库读取时反序列化JSON
func (k *KyConfig) Scan(value interface{}) error {
	bytes, ok := value.([]byte)
	if !ok {
		return errors.New("类型断言失败，无法将value转换为[]byte")
	}
	return json.Unmarshal(bytes, k)
}

// 实现driver.Valuer接口，用于向数据库存储时序列化JSON
func (k KyConfig) Value() (driver.Value, error) {
	return json.Marshal(k)
}

// 实现GORM的SchemaInterface接口，指定字段类型
func (KyConfig) GormDBDataType(db *gorm.DB, field *schema.Field) string {
	// 根据数据库类型返回合适的字段类型，SQLite中使用TEXT
	switch db.Dialector.Name() {
	case "sqlite", "sqlite3":
		return "TEXT"
	default:
		return "JSONB" // 其他数据库如PostgreSQL可以使用JSONB
	}
}

