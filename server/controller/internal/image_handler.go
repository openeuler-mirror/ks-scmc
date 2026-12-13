package internal

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"scmc/common"
	"scmc/common/tarsign"
	"scmc/model/db"
	"scmc/model/warnlog"
	"scmc/rpc"
	"scmc/rpc/middleware/auth"
	pb "scmc/rpc/pb/image"
	"scmc/rpc/pb/logging"
	"scmc/server/args"
)

type ImageUploadStream struct {
	ss pb.Image_UploadServer
}

func (s ImageUploadStream) Read() ([]byte, error) {
	r, err := s.ss.Recv()
	if err != nil {
		return nil, err
	}

	return r.ChunkData, nil
}

func (s ImageUploadStream) Context() context.Context {
	return s.ss.Context()
}

type ImageUpdateStream struct {
	ss pb.Image_UpdateServer
}

func (s ImageUpdateStream) Read() ([]byte, error) {
	r, err := s.ss.Recv()
	if err != nil {
		return nil, err
	}

