#!/bin/bash

# 配置参数
LOG_PATH="/var/log/keepalived"
LOG_FILE="${LOG_PATH}/check_rsync.log"  # 提前包裹双引号，统一规范
KEEPALIVED_CONF="/etc/keepalived/keepalived.conf"
