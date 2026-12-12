package internal

import (
	pb "scmc/rpc/pb/container"
	"sort"
	"strings"
)

func isOfflineStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "created", "exited", "dead", "maintenance":
		return true
	default:
		return false
	}
}

