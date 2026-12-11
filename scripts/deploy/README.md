# 安全容器后台部署

本文档源文件路径在项目仓库下 `scripts/deploy/README.md`

通过 `ansible-playbook` 完成自动化部署，支持两种场景后台服务部署

- 单节点后台服务
- 双节点高可用集群

## 0 安装依赖

下载并解压部署脚本 `ks-scmc-deploy-XXX.zip`，并进入解压后的部署目录（与 `deploy.yml` 同级目录）。

### 0.1 运行一键安装脚本

依赖安装统一通过脚本完成，不再需要手动按系统分支执行命令。

```bash
cd deps
chmod +x install_deps.sh
./install_deps.sh
```

脚本会自动读取 `/etc/.kyinfo` 的 `name`，进入 `deps/{name}` 并执行对应依赖安装命令。

如果脚本执行报错，请按提示检查：

- `/etc/.kyinfo` 是否存在且包含 `name` 字段
- `deps` 目录下是否存在与 `name` 同名的子目录

### 0.2 安装完成后自检（建议执行）

```bash
python3 --version
python3 -m pip --version
ansible --version
```

## 1 更新配置文件 `hosts`

### 1.1 主机列表

1. `HOST_A` 和 `HOST_B` 替换为自己环境的IP地址
2. 单节点场景下 `HOST_A` 和 `HOST_B` 只需要保留一个
3. `ansible_password` 是root用户密码
4. 双节点集群场景下必须配置 `other_host` (另一个节点的地址) 和 `server_id`

```yml
hosts:
  HOST_A:
    ansible_password: kylin.2022
    other_host: HOST_B
    server_id: 1
  HOST_B:
    ansible_password: kylin.2022
    other_host: HOST_A
    server_id: 2
```

### 1.2 配置选项

默认配置如下

```yml
vars:
  ansible_user: root
  ansible_connection: paramiko
  cluster:
    enabled: false
    virtual_ip:
    virtual_ip_nic:
  install:
    download_url: ''
    username: ''
    password: ''
    delete: false
    default_kernel: ''
    dest: /root/ks-scmc-packages.run
