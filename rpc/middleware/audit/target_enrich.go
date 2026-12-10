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

	switch m := v.(type) {
	case *container.StartRequest:
		if isContainerLifecycleAudit(logData) && logData.EventType == int64(logging.EVENT_TYPE_START_CONTAINER) {
			logData.Target = resolveContainerTargetFromLists(m.Ids)
		}
	case *container.StopRequest:
		if isContainerLifecycleAudit(logData) && logData.EventType == int64(logging.EVENT_TYPE_STOP_CONTAINER) {
			logData.Target = resolveContainerTargetFromLists(m.Ids)
		}
	case *container.RemoveRequest:
		if isContainerLifecycleAudit(logData) && logData.EventType == int64(logging.EVENT_TYPE_REMOVE_CONTAINER) {
			logData.Target = resolveContainerTargetFromLists(m.Ids)
		}
	case *container.RestartRequest:
		if isContainerLifecycleAudit(logData) && logData.EventType == int64(logging.EVENT_TYPE_RESTART_CONTAINER) {
			logData.Target = resolveContainerTargetFromLists(m.Ids)
		}
	case *image.DownloadRequest:
		if logData.EventModule == int64(logging.EVENT_MODULE_IMAGE) && logData.EventType == int64(logging.EVENT_TYPE_DOWNLOAD_IMAGE) {
			logData.Target = db.ResolveImageAuditTargetOne(m.ImageId)
		}
	case *image.ApproveRequest:
		if logData.EventModule == int64(logging.EVENT_MODULE_IMAGE) && logData.EventType == int64(logging.EVENT_TYPE_APPROVE_IMAGE) {
			logData.Target = db.ResolveImageAuditTargetOne(m.ImageId)
		}
	case *image.UpdateRequest:
		if logData.EventModule == int64(logging.EVENT_MODULE_IMAGE) && logData.EventType == int64(logging.EVENT_TYPE_UPDATE_IMAGE) {
			logData.Target = db.ResolveImageAuditTargetOne(m.ImageId)
		}
	case *image.RemoveRequest:
		if logData.EventModule == int64(logging.EVENT_MODULE_IMAGE) && logData.EventType == int64(logging.EVENT_TYPE_REMOVE_IMAGE) {
			logData.Target = db.ResolveImageAuditTarget(m.ImageIds)
		}
	}
}

func isContainerLifecycleAudit(logData *db.RuntimeLog) bool {
	if logData.EventModule != int64(logging.EVENT_MODULE_CONTAINER) {
		return false
	}
	switch logData.EventType {
	case int64(logging.EVENT_TYPE_START_CONTAINER),
		int64(logging.EVENT_TYPE_STOP_CONTAINER),
		int64(logging.EVENT_TYPE_REMOVE_CONTAINER),
		int64(logging.EVENT_TYPE_RESTART_CONTAINER):
		return true
	default:
		return false
	}
}

func resolveContainerTargetFromLists(lists []*container.ContainerIdList) string {
	var parts []string
	for _, list := range lists {
		if list == nil || list.NodeId <= 0 || len(list.ContainerIds) == 0 {
			continue
		}
		names := db.ResolveContainerNamesForNode(list.NodeId, list.ContainerIds)
		for _, cid := range list.ContainerIds {
			if cid == "" {
				continue
			}
			if n := names[cid]; n != "" {
				parts = append(parts, n)
			} else {
				parts = append(parts, cid)
			}
		}
	}
	return strings.Join(parts, ";")
}
