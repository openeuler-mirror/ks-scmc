#!/bin/bash
set -e  # 任意命令执行失败则脚本退出

# ===================== 配置项（可根据需要修改） =====================
GPG_USER_ID="ks-scmc <ks-scmc@kylinsec.com.cn>"  # 密钥归属（与生成命令一致）
PASSPHRASE=""                          # 私钥密码（空密码，仅测试用）
PUB_KEY_FILE="./public-key.txt"     # 公钥导出路径
SEC_KEY_FILE="./private-key.txt"     # 私钥导出路径
# ==================================================================

# 第一步：检查gpg是否安装
if ! command -v gpg &> /dev/null; then
    echo "[ERROR] GPG未安装，请先执行：yum install gnupg -y 或 apt install gnupg -y"
    exit 1
fi

# 第二步：检查密钥是否已存在（避免重复生成）
echo "[INFO] 检查是否已存在同名密钥..."
if gpg --list-keys "$GPG_USER_ID" &> /dev/null; then
    echo "[WARN] 密钥 $GPG_USER_ID 已存在，跳过生成步骤（如需重新生成，请先删除旧密钥）"
    # 提取已存在的密钥ID
    KEY_ID=$(gpg --list-keys --with-colons "$GPG_USER_ID" | grep -E '^fpr:' | cut -d':' -f10 | head -1)
else
    # 第三步：生成密钥（使用你指定的命令）
    echo "[INFO] 开始生成GPG密钥对..."
    gpg --batch --passphrase "$PASSPHRASE" --quick-generate-key "$GPG_USER_ID" rsa4096 default 0
    
    # 提取新生成的密钥ID（兼容不同gpg版本的输出格式）
    KEY_ID=$(gpg --list-keys --with-colons "$GPG_USER_ID" | grep -E '^fpr:' | cut -d':' -f10 | head -1)
    if [ -z "$KEY_ID" ]; then
        echo "[ERROR] 密钥生成失败，未提取到密钥ID"
        exit 1
    fi
    echo "[INFO] 密钥生成成功，密钥ID：$KEY_ID"
fi

# 第四步：导出公钥（ASCII armor格式，便于传输/保存）
echo "[INFO] 导出公钥到 $PUB_KEY_FILE..."
#gpg --armor --export "$KEY_ID" > "$PUB_KEY_FILE"
gpg --output "$PUB_KEY_FILE" --export "$KEY_ID" 


# 第五步：导出私钥（空密码无需交互，同样ASCII格式）
echo "[INFO] 导出私钥到 $SEC_KEY_FILE..."
#gpg --batch --passphrase "$PASSPHRASE" --armor --export-secret-keys "$KEY_ID" > "$SEC_KEY_FILE"
gpg --batch --passphrase "$PASSPHRASE" --output "$SEC_KEY_FILE" --export-secret-keys "$KEY_ID"

# 第六步：输出结果提示
echo -e "\n[SUCCESS] 操作完成！"
echo "├── 公钥文件：$(realpath $PUB_KEY_FILE)"
echo "├── 私钥文件：$(realpath $SEC_KEY_FILE)"
echo "├── 密钥ID：$KEY_ID"
echo -e "\n[⚠️  高危警告]："
echo "1. 私钥使用空密码（--passphrase ''），任何人获取该私钥文件即可冒用签名！"
echo "2. 私钥文件请严格限制权限（建议执行：chmod 600 $SEC_KEY_FILE）"
echo "3. 该密钥仅适合测试，绝对禁止用于生产环境！"
