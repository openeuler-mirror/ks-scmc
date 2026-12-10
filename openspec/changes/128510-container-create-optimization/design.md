## Context

当前安全容器系统中，容器的启动命令（start_command/cmd 字段）在容器创建时设定，创建后无法修改。用户需求是在容器生命周期内能够动态调整启动脚本（默认为 do.sh），提升容器配置的灵活性。

**当前状态**：
- 容器配置通过 `ContainerConfigs` 消息定义，包含 `cmd` 字段用于启动命令
- 更新容器配置通过 `Update` RPC 方法实现，但 primarily 用于资源限制、网络等配置
- 启动命令修改需要通过完整的 Update 接口，缺乏明确的语义支持
- 操作日志已通过 `RuntimeLog` 机制实现，支持容器相关的事件记录

## Goals / Non-Goals

**Goals:**
- 允许用户独立修改容器启动命令（无需重写整个容器配置）
- 修改后触发重启通知，明确告知用户 "修改成功，需重启容器后生效"
- 所有启动命令修改操作自动记录到 operation logs（runtime_logs 表）
- 保持向后兼容，现有容器 DEFAULT 启动命令为 do.sh

**Non-Goals:**
- 不改变容器创建时的默认启动命令逻辑（仍为 do.sh）
- 不影响容器的其他配置更新流程
- 不引入新的数据库表结构
- 不修改现有的安全策略和权限模型

## Decisions

### 1. 新增独立的 UpdateStartCommand RPC 方法

**Decision**: 在 `container.proto` 中添加 `UpdateStartCommand` 方法，而非复用现有的 `Update` 方法。

**Rationale**:
- 语义清晰：专门用于启动命令更新
- 安全隔离：独立的参数校验逻辑，避免误改其他配置
- UI 简化：前端可单独调用此接口，无需传递完整配置

**Alternative considered**: 复用 `Update` 方法，但需要传递完整的 `ContainerConfigs`，增加误操作风险。

### 2. 采用异步通知机制

**Decision**: 启动命令修改成功后，立即返回成功响应，通过预定义消息告知用户需重启容器。

**Rationale**:
- 保持 API 响应快速
- 重启是用户显式操作，不应阻塞更新接口
- 通知消息在 client 端统一处理显示

### 3. 操作日志记录

**Decision**: 在 `UpdateStartCommand` handler 中调用 `db.CreateRuntimeLog` 记录操作日志。

**Rationale**:
- 复用现有的日志机制
- 包含用户、容器、操作类型、时间戳等信息
- 事件类型使用新定义的 `UPDATE_CONTAINER_START_COMMAND = 207`

**Alternative considered**: 审计日志中间件自动捕获，但会丢失具体的启动命令变更详情。

### 4. 无需修改数据库表结构

**Decision**: 使用现有 `container` 表的 `cmd` 字段（或通过 `ContainerConfigs` 的 cmd 字段存储）。

**Rationale**:
- 最小化变更范围
- 不需要数据库迁移
- 通过 JSON 序列化保存到现有表结构

### 5. 启动命令校验逻辑

**Decision**: 仅进行基础校验（长度限制），不限制具体命令内容。

**Rationale**:
- 用户可能需要运行各种脚本
- 命令安全性通过进程白名单/黑名单机制保证
- 过度校验会限制灵活性

## Risks / Trade-offs

| Risk | Mitigation |
|------|------------|
| 启动命令修改后容器无法正常启动 | 通过 operation log 记录变更历史，便于回滚；UI 提供当前命令显示 |
| 多次快速修改导致日志膨胀 | 现有的日志清理任务（CleanLogs）自动处理 |
| 用户忽略"需重启"通知 | UI 醒目提示；容器状态显示中加入"配置待重启"标识 |
| 并发修改同一容器配置 | 通过数据库事务隔离；.LogError 中记录具体变更前后值 |

## Migration Plan

### 代码变更步骤

1. **更新 proto 定义** (`rpc_proto/container.proto`)
   - 添加 `UpdateStartCommandRequest` 和 `UpdateStartCommandReply` 消息类型
   - 在 service Container 中添加 `UpdateStartCommand` RPC 方法

2. **生成 gRPC 代码**
   ```bash
   cd rpc && make
   ```

3. **实现 handler** (`server/controller/internal/container_handler.go`)
   - 实现 `UpdateStartCommand` 方法
   - 调用 agent 执行实际更新
   - 记录 operation log

4. **注册后台日志写入** (`server/controller/controller.go`)
   - 确保 `RuntimeLogWriter` goroutine 已启动

5. **前端更新** (`ks-scmc-gui/src/base/interface/container.cpp`)
   - 添加 `UpdateStartCommand` 客户端调用
   - UI 添加启动命令编辑入口
   - 修改成功后显示"需重启"提示

### 部署

1. 先更新 Controller 服务（包含新 RPC 方法）
2. 登录 MySQL 确认 `containers` 表包含 `cmd` 字段
3. 部署新的 GUI 版本

### Rollback Strategy

如需回滚：
1. 恢复旧版本 Controller 和 GUI
2. 新的 UpdateStartCommand 调用将失败（方法不存在），不会导致数据损坏
3. 操作日志保留完整变更历史

## Open Questions

1. **是否需要启动命令回滚功能？**
   - 当前设计只记录日志，如需回滚需手动操作
   - 建议：暂不实现，通过操作日志追溯即可

2. **是否需要启动命令版本快照？**
   - 当前设计不保存历史版本
   - 建议：暂不实现，操作日志已包含变更详情

3. **UI 交互细节**
   - 修改后是自动弹出重启提示，还是仅在容器列表显示状态？
   - 建议：修改成功显示Toast提示"修改成功，需重启容器后生效"；容器列表状态栏显示"配置已修改"
