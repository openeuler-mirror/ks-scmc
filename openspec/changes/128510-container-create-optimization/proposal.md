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
