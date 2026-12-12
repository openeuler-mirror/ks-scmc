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
image_path() {
    # 纯awk提取，减少管道，提高效率；声明局部变量，避免全局污染
    local docker_img_path
    docker_img_path=$(awk -F'[=\t ]+' '/^image-dir/ {gsub(/"/, "", $2); print $2; exit}' "${SCMC_CONFIG_PATH}")


    # 非空校验与合法性校验
    if [ -z "${docker_img_path}" ]; then
        log_print "获取本地image path失败：未在${SCMC_CONFIG_PATH}中找到有效image-dir配置" "ERROR"
        exit 1
    fi

    # 覆盖全局变量，更新为动态提取的路径
    LOCAL_SYNC_DIR="${docker_img_path}"
    log_print "成功获取本地镜像路径：${LOCAL_SYNC_DIR}" "INFO"
}

init_log() {
    # 变量全包裹双引号，避免特殊字符问题
    if [ ! -d "${LOG_PATH}" ]; then
        mkdir -p "${LOG_PATH}"
        chmod 755 "${LOG_PATH}"  # 明确目录权限，仅所有者可写
    fi

    if [ ! -f "${LOG_FILE}" ]; then
        touch "${LOG_FILE}"
        chmod 644 "${LOG_FILE}"  # 安全权限：所有者读写，其他仅可读，移除777
    fi

    # 初始化本地同步目录，避免rsync因目录不存在失败
    if [ ! -d "${LOCAL_SYNC_DIR}" ]; then
        mkdir -p "${LOCAL_SYNC_DIR}"
        chmod 755 "${LOCAL_SYNC_DIR}"
        log_print "本地同步目录不存在，已自动创建：${LOCAL_SYNC_DIR}"
    fi
}

# 前置校验：检查关键命令与配置文件是否存在
pre_check() {
    # 检查rsync命令是否安装
    if ! command -v rsync &> /dev/null; then
        log_print "前置校验失败：未安装rsync命令，请先安装rsync " "ERROR"
        exit 1
    fi

    # 检查Keepalived配置文件是否存在
    if [ ! -f "${KEEPALIVED_CONF}" ]; then
        log_print "前置校验失败：Keepalived配置文件不存在：${KEEPALIVED_CONF}" "ERROR"
        exit 1
    fi

    # 检查SCMC配置文件是否存在
    if [ ! -f "${SCMC_CONFIG_PATH}" ]; then
        log_print "前置校验失败：SCMC配置文件不存在：${SCMC_CONFIG_PATH}" "ERROR"
        exit 1
    fi

    log_print "前置校验通过，所有必要命令与配置文件均存在" "INFO"
}

get_vip() {
    local vip
    # 变量包裹双引号，避免配置文件路径含特殊字符
    vip=$(grep "virtual_ipaddress" -A 1 "${KEEPALIVED_CONF}" | grep -v "virtual_ipaddress")
    vip=${vip// /}
    vip=${vip%/*}

    # 非空校验
    if [ -z "${vip}" ]; then
        log_print "提取VIP失败！配置文件中未找到有效virtual_ipaddress配置"
        exit 1
    fi

    # 新增IP格式校验（IPv4）
    if ! echo "${vip}" | grep -qE '^([0-9]{1,3}\.){3}[0-9]{1,3}$'; then
        log_print "提取的VIP格式无效：${vip}，请检查Keepalived配置文件"
        exit 1
    fi

    echo "${vip}"
}

check_vip() {
    local vip="$1"
    # 精确匹配VIP，避免子网冲突，变量包裹双引号
    cnt=$(ip addr | grep -wc "${vip}")
    if [ "${cnt}" -eq 1 ];then
        log_print "Node is vip node, skip rsync pull."
        exit 1
    else
        log_print "Node not vip node, check rsync pull."
    fi
}

run_rsync_pull() {
    local vip="$1"
    log_print "开始执行rsync同步：从${vip}::scmc-images到${LOCAL_SYNC_DIR}"
    if rsync -avz --progress  "${vip}"::scmc-images "${LOCAL_SYNC_DIR}" 2>>"${LOG_FILE}"; then
        log_print "rsync同步操作执行成功!"
    else
        log_print "rsync同步操作执行失败! 错误详情请查看：${LOG_FILE}"
        exit 1  # 同步失败退出，明确脚本状态
    fi
}

# 入口
main() {
    pre_check
    image_path
    init_log
    local vip=$(get_vip)
    check_vip "${vip}"
    run_rsync_pull "${vip}"
    log_print "脚本执行完成"
}

main

