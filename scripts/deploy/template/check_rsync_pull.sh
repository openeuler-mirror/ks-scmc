#!/bin/bash

# 配置参数
LOG_PATH="/var/log/keepalived"
LOG_FILE="${LOG_PATH}/check_rsync.log"  # 提前包裹双引号，统一规范
KEEPALIVED_CONF="/etc/keepalived/keepalived.conf"
LOCAL_SYNC_DIR="/var/lib/ks-scmc/images/"
SCMC_CONFIG_PATH="/etc/ks-scmc/server.toml"

# 统一日志函数：实时获取时间，确保时效性和格式统一
log_print() {
    local log_content="$1"
    local current_time=$(date "+%F  %H:%M:%S")  # 每次日志都获取当前时间
    printf 'Time: %s\t %s\n' "${current_time}" "${log_content}" >> "${LOG_FILE}"
}

# 动态提取镜像路径函数
