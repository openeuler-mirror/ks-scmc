# -*- coding: utf-8 -*-

import grpc
import logging_pb2
import logging_pb2_grpc


class RpcClient(object):
    def __init__(self, addr, name, token):
        self._addr = addr
        self._md = (
            ('x-api-client-name', name),
            ('x-api-client-token', token),
        )

    def _chan(self):
        return grpc.insecure_channel(self._addr)

    def query_runtime_log(self, **kwargs):
        """ 查询审计事件日志 """
        with self._chan() as chan:
            stub = logging_pb2_grpc.LoggingStub(chan)
            return stub.ListRuntime(
                logging_pb2.ListRuntimeRequest(**kwargs),
