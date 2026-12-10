## Why

Safe Container V1.3 需要优化容器创建流程，允许用户在容器创建后修改启动命令。当前系统要求容器启动命令在创建时固定，无法灵活调整。此变更使管理员能够动态修改容器启动脚本（如 do.sh），提升容器配置的灵活性和管理效率，同时通过操作日志记录确保变更可追溯。

## What Changes

- 允许用户修改已创建容器的启动命令（start_command 字段）
- 修改后需重启容器才能生效，系统需通知用户 "修改成功，需重启容器后生效"
- 默认启动命令为 do.sh，支持用户自定义修改
- 所有启动命令修改操作必须记录到操作日志（operation logs）

## Capabilities

### New Capabilities
- `container-start-command-update`: 支持修改容器启动命令的 API 能力，包括更新逻辑、重启通知和操作审计

### Modified Capabilities
None

## Impact

**Affected Code:**
- `rpc_proto/container.proto` - 需要添加更新启动命令的 RPC 方法
- `server/controller/internal/container_handler.go` - 实现启动命令更新逻辑
- `model/db/container.go` - 容器模型需要支持 start_command 字段更新
- `common/tasks/` - 可能需要添加容器重启相关任务
- `server/controller/controller.go` - 可能需要注册新的后台任务

**API Changes:**
- 新增 `UpdateContainerStartCommand` gRPC 方法
- 前端需要修改 UI 以支持启动命令编辑和重启触发

**Database:**
- Container 表需要确保 start_command 字段可更新

**User Experience:**
- 容器配置页面需要添加启动命令编辑功能
- 修改后显示警告消息："修改成功，需重启容器后生效"
- 需要提供容器重启入口或提示
