#!/bin/bash
set -e  # 任意命令执行失败则脚本退出

# ===================== 配置项（可根据需要修改） =====================
GPG_USER_ID="ks-scmc <ks-scmc@kylinsec.com.cn>"  # 密钥归属（与生成命令一致）
PASSPHRASE=""                          # 私钥密码（空密码，仅测试用）
PUB_KEY_FILE="./public-key.txt"     # 公钥导出路径
SEC_KEY_FILE="./private-key.txt"     # 私钥导出路径
# ==================================================================

# 第一步：检查gpg是否安装
