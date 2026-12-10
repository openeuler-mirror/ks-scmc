## 1. Proto Definition

- [ ] 1.1 Add `UpdateStartCommandRequest` message to `rpc_proto/container.proto`
- [ ] 1.2 Add `UpdateStartCommandReply` message to `rpc_proto/container.proto`
- [ ] 1.3 Add `UpdateStartCommand` RPC method to `service Container` in `container.proto`
- [ ] 1.4 Import `logging.proto` if not already imported for event type constants
- [ ] 1.5 Add `UPDATE_CONTAINER_START_COMMAND = 207` to `EVENT_TYPE` enum in `logging.proto`

## 2. Generate gRPC Code

- [ ] 2.1 Run `cd rpc && make` to regenerate protobuf code
