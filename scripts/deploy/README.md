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
  mysql:
    root_password: kylin.2023
    scmc_password: kylin@2023
  docker_dir: /var/lib/docker
  image_dir: /var/lib/ks-scmc/images
  script_dir: /etc/ks-scmc
```

1. 集群高可用配置项 `cluster`
  - 开关 `enabled`: true 进行双节点高可用集群配置
  - 虚拟IP即网卡 `virtual_ip` `virtual_ip_nic`: 开启集群时必须配置
2. 安装包配置项 `install`
  - 下载链接 `download_url`: 不为空会自动下载
    - 下载链接需要认证信息时可补充 `username` `password`
  - `default_kernel`: 替换默认内核版本
  - `delete`: 安装完成后自动删除安装包文件开关
  - `dest`: 安装包文件位置
3. 数据库配置项 `mysql`
  - `root_password`: 数据库root用户密码
  - `scmc_password`: 后台服务访问数据库的密码
4. `docker_dir`: docker数据存放目录
5. `image_dir`: 上传镜像文件保存的目录
6. 其他未标注的配置项不建议修改

## 2 运行自动化配置流程

```bash
ansible-playbook deploy.yml --skip-tags "install" 
```

### 2.1 部署结束后自动清理 `hosts` 中的密码

为降低客户现场明文密码残留风险，`deploy.yml` 在**全部任务执行完毕后**会自动执行 `steps/98_sanitize_hosts.yml`，在**执行 playbook 的控制机**上（`delegate_to: localhost` + `run_once: true`）直接改写与 `deploy.yml` 同目录的 **`hosts`** 文件。

**清理规则**：将下列字段的值统一改为 YAML 空字符串 **`""`**（键名保留，便于下次部署前重新填写）：

- 每台主机下的 `ansible_password`
- `vars.install` 下的 `password`（下载安装包用的密码；仅匹配键名为 `password` 的行，**不会**误改 `ansible_password` 等）
- `vars.mysql` 下的 `root_password`、`scmc_password`
- `vars.influxdb` 下的 `influxdb_password`
- `vars` 下的 `rsync_password`

**说明**：

- **不会**生成 `hosts.bak` 备份文件，清理为就地覆盖；若需留存密码请自行在运行 playbook 前备份 `hosts`。
- 若本次**不希望**执行清理（例如仍需保留明文用于重复调试），可加：`--skip-tags "sanitize"`。
- 清理后再次执行部署前，须在 `hosts` 中重新填入上述密码字段。

### 节约时间的技巧

有时候一部分配置已经完成，比如已经依赖包已经安装，而且数据库也配好了。可以通过 `--skip-tags` 选项来跳过这两个步骤

```shell
ansible-playbook deploy.yml --skip-tags "install,mysql"
```

可跳过的步骤如下:

- install: 安装包
- mysql: 数据库配置
- image: 镜像服务配置
- vip: 虚拟IP配置
- sanitize: 部署结束后清理 `hosts` 中的敏感密码（默认会执行；跳过则保留明文）

## 3 注意事项

### 3.1 需要执行自动安装重启步骤，需要在服务器之外的机器运行

自动安装重启过程会重启服务器，因此 `ansible-playbook` 命令要在服务器之外的机器上运行

如果是在服务器上运行 `ansible-playbook`, 下载安装包、执行安装、替换默认内核、重启这些步骤都需要手动执行

### 3.2 部署步骤一直卡在重启服务器，实际服务器已完成重启

按 `Ctrl-C` 中止等待

再执行命令 `ansible-playbook deploy.yml --skip-tags "install"` 跳过安装环节继续剩下的流程

### 3.3 系统启用 ks-agent, ansible 运行会卡住

编辑文件 `/etc/bashrc`, 找到 ks-agent 相关的代码行将其注释保存，待安装完成后再恢复

### 3.4 镜像签名GPG密钥

生成密钥

```shell
# 根据提示输入信息，需要记住ID，在输出结果 gpg: key C5885179647A3BA4 marked as ultimately trusted
# 其中的C5885179647A3BA4 即是ID。
gpg --full-generate-key
```

导出公钥

```shell
gpg --output public-key.txt --export C5885179647A3BA4
```

导出私钥

```shell
gpg --output private-key.txt --export-secret-keys C5885179647A3BA4
```

导入密钥

```shell
gpg --import private-key.txt
```

对文件签名

```shell
# -u 指定密钥ID
gpg -u C5885179647A3BA4 --detach-sign [被签名文件]
```
