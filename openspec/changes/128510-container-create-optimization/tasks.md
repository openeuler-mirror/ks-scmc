## 1. Proto Definition

- [ ] 1.1 Add `UpdateStartCommandRequest` message to `rpc_proto/container.proto`
- [ ] 1.2 Add `UpdateStartCommandReply` message to `rpc_proto/container.proto`
- [ ] 1.3 Add `UpdateStartCommand` RPC method to `service Container` in `container.proto`
- [ ] 1.4 Import `logging.proto` if not already imported for event type constants
- [ ] 1.5 Add `UPDATE_CONTAINER_START_COMMAND = 207` to `EVENT_TYPE` enum in `logging.proto`

## 2. Generate gRPC Code

- [ ] 2.1 Run `cd rpc && make` to regenerate protobuf code
- [ ] 2.2 Verify new RPC method signatures in generated code
- [ ] 2.3 Verify new event type constants in loggingpb

## 3. Controller Handler Implementation

- [ ] 3.1 Implement `UpdateStartCommand` in `server/controller/internal/container_handler.go`
- [ ] 3.2 Add input validation (node_id, container_id, cmd)
- [ ] 3.3 Query node by ID and establish agent connection
- [ ] 3.4 Forward request to agent's UpdateStartCommand
- [ ] 3.5 Record operation log via `db.CreateRuntimeLog` after successful update
- [ ] 3.6 Handle error cases (container not found, network errors, etc.)

## 4. Agent Handler Implementation

- [ ] 4.1 Implement `UpdateStartCommand` in `server/agent/internal/container_handler.go`
- [ ] 4.2 Update container config with new start command
- [ ] 4.3 Save updated configuration to disk/DB
- [ ] 4.4 Return success response with restart requirement notification

## 5. Operation Logging

- [ ] 5.1 Create `runtimeLogChan` entry for start command update (if not using existing)
- [ ] 5.2 Format log detail with old and new command values
- [ ] 5.3 Verify log entry appears in runtime_logs table
- [ ] 5.4 Test log audit trail with database query

## 6. Frontend Implementation

- [ ] 6.1 Add `UpdateStartCommand` call in `ks-scmc-gui/src/base/interface/container.cpp`
- [ ] 6.2 Add start command edit field in configuration page
- [ ] 6.3 Implement "修改成功，需重启容器后生效" toast notification
- [ ] 6.4 Add "配置已修改" status indicator in container list
- [ ] 6.5 Show current start command in container inspect view

## 7. Testing

- [ ] 7.1 Write unit test for `UpdateStartCommand` handler
- [ ] 7.2 Write integration test for end-to-end flow
- [ ] 7.3 Verify operation log entry format
- [ ] 7.4 Test error handling (invalid container, network failure)
- [ ] 7.5 Test restart flow applies new start command

## 8. Documentation

- [ ] 8.1 Update API documentation with new `UpdateStartCommand` method
- [ ] 8.2 Add user guide for modifying container start command
- [ ] 8.3 Document the restart requirement in release notes
