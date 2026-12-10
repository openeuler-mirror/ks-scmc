## ADDED Requirements

### Requirement: Update container start command

The system SHALL allow管理员修改已创建容器的启动命令。容器启动命令定义了容器运行时执行的默认脚本（通常为 do.sh）。

修改启动命令后，容器不会自动应用新配置，用户必须显式重启容器才能使新设置生效。

#### Scenario: Update container start command successfully

- **WHEN** 管理员在容器配置页面 edit start command field (e.g., changed from `do.sh` to `custom-start.sh`)
