## ADDED Requirements

### Requirement: Update container start command

The system SHALL allow管理员修改已创建容器的启动命令。容器启动命令定义了容器运行时执行的默认脚本（通常为 do.sh）。

修改启动命令后，容器不会自动应用新配置，用户必须显式重启容器才能使新设置生效。

#### Scenario: Update container start command successfully

- **WHEN** 管理员在容器配置页面 edit start command field (e.g., changed from `do.sh` to `custom-start.sh`)
- **AND** 点击"保存"按钮提交更新
- **THEN** 系统返回成功消息 "修改成功，需重启容器后生效"
- **AND** 操作日志记录中包含事件类型 `UPDATE_CONTAINER_START_COMMAND (207)`
- **AND** 日志中记录变更前后的启动命令值
- **AND** UI 显示"配置已修改"状态标识

#### Scenario: Failed update due to invalid container state

- **WHEN** 尝试修改已删除或不存在的容器的启动命令
- **THEN** 系统返回错误消息 "容器不存在"
- **AND** 不记录操作日志

#### Scenario: View updated start command

- **WHEN** 管理员在容器配置页面查看启动命令
- **THEN** 系统显示最近一次修改后的启动命令值
- **AND** 如果容器已重启，显示最新应用的命令

#### Scenario: Restart container to apply changes

- **WHEN** 管理员执行容器重启操作
- **THEN** 容器使用新的启动命令重新启动
- **AND** UI 更新状态，移除"配置已修改"标识

### Requirement: Log start command modifications

The system SHALL record all start command modification operations in the runtime_logs table for audit purposes.

#### Scenario: Operation log entry structure

- **WHEN** 启动命令被修改
- **THEN** 日志条目包含以下字段：
  - `event_type`: 207 (UPDATE_CONTAINER_START_COMMAND)
  - `event_module`: 2 (CONTAINER)
  - `node_id`: 容器所在节点ID
  - `user_id`: 执行修改的用户ID
  - `target`: 容器名称
  - `detail`: 包含原命令和新命令的 JSON 描述，例如：`{"old_command": "do.sh", "new_command": "custom-start.sh"}`

### Requirement: Default start command

The system SHALL use `do.sh` as the default start command for newly created containers unless explicitly specified otherwise during creation.

#### Scenario: Create container with default command

- **WHEN** 创建新容器且未指定启动命令
- **THEN** 容器的启动命令设置为 `do.sh`

#### Scenario: Create container with custom command

- **WHEN** 创建新容器时指定了自定义启动命令
- **THEN** 容器的启动命令设置为指定的命令

### Requirement: Agent-side start command update

The agent service SHALL apply the updated start command to the container configuration when the update request is received.

#### Scenario: Agent updates container config

- **WHEN** Controller 传入新的启动命令
- **THEN** Agent 更新本地容器配置文件/元数据
- **AND** 返回更新成功响应

#### Scenario: Agent notifies of restart requirement

- **WHEN** 启动命令更新完成
- **THEN** Agent 返回响应，包含重启提示信息

## MODIFIED Requirements

None.

## REMOVED Requirements

None.

## RENAMED Requirements

None.
