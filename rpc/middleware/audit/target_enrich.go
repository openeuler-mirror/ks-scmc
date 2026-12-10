package audit

import (
	"strings"

	"google.golang.org/protobuf/proto"

	"scmc/model/db"
	"scmc/rpc/pb/container"
	"scmc/rpc/pb/image"
	"scmc/rpc/pb/logging"
)

func enrichRuntimeLogTarget(logData *db.RuntimeLog, v proto.Message) {
	if logData == nil || v == nil {
		return
	}
