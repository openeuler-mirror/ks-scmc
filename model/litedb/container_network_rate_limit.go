package litedb

import (
	"fmt"

	log "github.com/sirupsen/logrus"
)

// NetworkLimit 定义一个结构体来映射数据库表
type NetworkLimit struct {
	ID                     int64 `gorm:"primaryKey;not null"`
	ContainerID            string
	DockerInterfaceName    string
	ContainerInterfaceName string
	NetWbw                 float64 // 上行带宽(Mbps)
	NetRbw                 float64 // 下行带宽(Mbps)
	CreatedAt              int64   `gorm:"autoCreateTime"`
	UpdatedAt              int64   `gorm:"autoUpdateTime"`
}

func (NetworkLimit) TableName() string {
	return "container_network_limits"
}

func CreateNetworkLimit(data *NetworkLimit) error {
	if data == nil {
		return nil
	}
	db, err := getConn()
	if err != nil {
		return err
	}
	result := db.Create(data)
	if result.Error != nil {
		log.Warnf("DB create networklimit err: %v", result.Error)
		return result.Error
	}
	return nil
}

func UpdateNetworkLimit(data *NetworkLimit) error {
