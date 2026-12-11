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
