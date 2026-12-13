package internal

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/ioutil"
	"os"
	"strings"

	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/openpgp"

	"scmc/common"
	"scmc/common/tarsign"

	"golang.org/x/sys/unix"
)

const ManifestFileName = "manifest.json"

func imageDir() string {
	return common.Config.Controller.ImageDir
}

func imageSigner() string {
	return common.Config.Controller.ImageSigner
}

func imageMaxSize() int64 {
	return int64(common.Config.Controller.ImageMaxSize)
}

// 获取指定路径所在分区的剩余空间（字节）
func getAvailableDiskSpace(path string) (uint64, error) {
	var stat unix.Statfs_t
	err := unix.Statfs(path, &stat)
	if err != nil {
		return 0, fmt.Errorf("获取磁盘空间信息失败: %v", err)
	}
	// Bavail 是普通用户可用的空闲块数，Bsize 是块大小
	available := stat.Bavail * uint64(stat.Bsize)
	return available, nil
}

type ImageFileStream interface {
	Read() ([]byte, error)
	Context() context.Context
}

type ImageFile struct {
	f        *os.File
	size     int64 // max size
	wsize    int64 // size writed of image file
	sha2     hash.Hash
	dockerID string
}

func NewImageFile(name, version string, size int64) (*ImageFile, error) {
	f, err := ioutil.TempFile(imageDir(), fmt.Sprintf("%s_%s_*.tar", name, version))
	if err != nil {
		log.Warnf("Create file err=%v", err)
		return nil, err
	}

	return &ImageFile{
		size:  size,
		f:     f,
		wsize: 0,
		sha2:  sha256.New(),
	}, nil
