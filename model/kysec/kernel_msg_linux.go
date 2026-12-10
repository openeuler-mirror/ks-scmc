// +build linux

package kysec

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	log "github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"scmc/common"
)

// 与 ks-scmc-kmod/ksimc_uapi.h 保持一致。
const (
	ksimcMsgMagic       = 0x4B53494D
	ksimcMsgMaxPayload  = 64 * 1024
	ksimcIocMagic       = 'K'
	_iocDirShift        = 30
	_iocSizeShift       = 16
	_iocTypeShift       = 8
	_iocNrShift         = 0
	_iocWrite           = 1
)

type ksimcIocPolicy struct {
	MsgType    uint32
	PayloadLen uint32
	PayloadPtr uint64
}

func ksimcIOC(dir, typ, nr, size uintptr) uint {
	return uint((dir << _iocDirShift) | (size << _iocSizeShift) | (typ << _iocTypeShift) | (nr << _iocNrShift))
}

func ksimcIOCPolicy() uint {
	var z ksimcIocPolicy
	sz := uintptr(unsafe.Sizeof(z))
	return ksimcIOC(_iocWrite, uintptr(ksimcIocMagic), 1, sz)
}

var auditLogStarted uint32
var ksimcSendSeq uint32

const (
	NLMSG_COM_TYPE_REQUEST = 3
	NLMSG_COM_TYPE_NOTIFY  = 4

	NLMSG_FUNC_TYPE_WL  = 1
	NLMSG_FUNC_TYPE_AC  = 2
	NLMSG_FUNC_TYPE_NET = 3
	NLMSG_FUNC_TYPE_PL  = 4

	NLMSG_ACTION_TYPE_ADD     = 1
	NLMSG_ACTION_TYPE_DEL     = 2
	NLMSG_ACTION_TYPE_FREE    = 3
	NLMSG_ACTION_TYPE_ENABLED = 4
)

var localEndian binary.ByteOrder = binary.LittleEndian

func init() {
	buf := [2]byte{}
	*(*uint16)(unsafe.Pointer(&buf[0])) = uint16(0x1234)
	switch buf {
	case [2]byte{0x34, 0x12}:
		localEndian = binary.LittleEndian
	case [2]byte{0x12, 0x34}:
		localEndian = binary.BigEndian
	default:
		panic("Could not determine local endianness.")
	}
}

func ksimcDevicePath() string {
	if p := strings.TrimSpace(common.Config.Ksimc.Device); p != "" {
		return p
	}
	return "/dev/ksimc"
}

func setNlmsgType(x, y, z int) uint16 {
	return uint16(((x) << 12) | ((y) << 8) | ((z) << 4))
}

// 与 policy-tools 一致：PROCESS(WL)、NET 走 ioctl；FILE(AC)、PROCESS_PATH(PL) 走带帧 write。
func policyPreferIoctl(msgType uint16) bool {
	ft := (int(msgType) >> 8) & 0xF
	return ft == NLMSG_FUNC_TYPE_WL || ft == NLMSG_FUNC_TYPE_NET
}

func ksimcIoctlPolicy(fd int, msgType uint16, payload []byte) error {
	if len(payload) == 0 || len(payload) > ksimcMsgMaxPayload {
		return os.ErrInvalid
	}
	var iop ksimcIocPolicy
	iop.MsgType = uint32(msgType)
	iop.PayloadLen = uint32(len(payload))
	iop.PayloadPtr = uint64(uintptr(unsafe.Pointer(&payload[0])))
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(ksimcIOCPolicy()), uintptr(unsafe.Pointer(&iop)))
	runtime.KeepAlive(&iop)
	runtime.KeepAlive(payload)
	if e != 0 {
		return e
	}
	return nil
}

func ksimcWriteFramed(fd int, payload []byte, msgType uint16) error {
	if len(payload) == 0 || len(payload) > ksimcMsgMaxPayload {
		return os.ErrInvalid
	}
	seq := atomic.AddUint32(&ksimcSendSeq, 1)
	total := uint32(16 + len(payload))
	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[0:4], ksimcMsgMagic)
	binary.LittleEndian.PutUint32(buf[4:8], total)
	binary.LittleEndian.PutUint32(buf[8:12], uint32(msgType))
	binary.LittleEndian.PutUint32(buf[12:16], seq)
	copy(buf[16:], payload)
	n, err := unix.Write(fd, buf)
	if err != nil {
		return err
	}
	if n != int(total) {
		return fmt.Errorf("ksimc write short: %d/%d", n, total)
	}
	return nil
}

func sendKsimcPolicy(fd int, payload []byte, msgType uint16) error {
	if policyPreferIoctl(msgType) {
		return ksimcIoctlPolicy(fd, msgType, payload)
	}
	return ksimcWriteFramed(fd, payload, msgType)
}

func initKsimcPolicy() (int, error) {
	path := ksimcDevicePath()
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	return fd, nil
}

func deinitKsimc(fd int) {
	if fd >= 0 {
		_ = unix.Close(fd)
	}
}

func readFullKsimc(fd int, buf []byte) error {
	off := 0
	for off < len(buf) {
		n, err := unix.Read(fd, buf[off:])
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return err
		}
		if n == 0 {
			if off == 0 {
				return io.EOF
			}
			return fmt.Errorf("ksimc: unexpected EOF after %d bytes", off)
		}
		off += n
	}
	return nil
}

func recvKsimcAuditPayload(fd int) ([]byte, error) {
	buf := make([]byte, 16+ksimcMsgMaxPayload)
	n, err := unix.Read(fd, buf)
	if err != nil {
		if errors.Is(err, unix.EINTR) {
			return recvKsimcAuditPayload(fd)
		}
		return nil, err
	}
	if n == 0 {
		return nil, io.EOF
	}
	if n < 16 {
		if err := readFullKsimc(fd, buf[n:16]); err != nil {
			return nil, err
		}
		n = 16
	}
	magic := binary.LittleEndian.Uint32(buf[0:4])
	length := binary.LittleEndian.Uint32(buf[4:8])
	if magic != ksimcMsgMagic {
		return nil, fmt.Errorf("ksimc: bad magic %#x", magic)
	}
	if length < 16 || length > 16+ksimcMsgMaxPayload {
		return nil, fmt.Errorf("ksimc: bad length %d", length)
	}
	lim := int(length)
	if n > lim {
		return nil, fmt.Errorf("ksimc: read past frame %d>%d", n, lim)
	}
	for n < lim {
		nn, err := unix.Read(fd, buf[n:lim])
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return nil, err
		}
		if nn == 0 {
			return nil, fmt.Errorf("ksimc: short frame need %d have %d", length, n)
		}
		n += nn
	}
	if n != lim {
		return nil, fmt.Errorf("ksimc: length mismatch %d/%d", n, length)
	}
	rem := lim - 16
	if rem <= 0 {
		return nil, nil
	}
	out := make([]byte, rem)
	copy(out, buf[16:lim])
	return out, nil
}

func GetAuditLog() {
	if !atomic.CompareAndSwapUint32(&auditLogStarted, 0, 1) {
		log.Warnf("GetAuditLog already started, ignore duplicate call")
		return
	}

	fd := -1
	path := ksimcDevicePath()
	for {
		if fd < 0 {
			var err error
			fd, err = unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if err != nil {
				if errors.Is(err, unix.EBUSY) {
					log.Warnf("GetAuditLog: audit reader slot busy (another process holds %s), retry in 2s", path)
				} else {
					log.Warnf("GetAuditLog: open %s: %v", path, err)
				}
				time.Sleep(2 * time.Second)
				continue
			}
		}

		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, err := unix.Poll(pfd, -1)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			log.Warnf("GetAuditLog: poll: %v", err)
			_ = unix.Close(fd)
			fd = -1
			time.Sleep(2 * time.Second)
			continue
		}
		if pfd[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			log.Warnf("GetAuditLog: poll hangup/err (revents=0x%x)", pfd[0].Revents)
			_ = unix.Close(fd)
			fd = -1
			time.Sleep(2 * time.Second)
			continue
		}
		if pfd[0].Revents&unix.POLLIN == 0 {
			continue
		}

		buf, err := recvKsimcAuditPayload(fd)
		if err != nil {
			if errors.Is(err, io.EOF) {
				log.Warnf("GetAuditLog: EOF on %s", path)
				_ = unix.Close(fd)
				fd = -1
				time.Sleep(2 * time.Second)
				continue
			}
			log.Warnf("GetAuditLog: recv: %v", err)
			_ = unix.Close(fd)
			fd = -1
			time.Sleep(2 * time.Second)
			continue
		}
		if len(buf) == 0 {
			continue
		}

		logHdrlen := int32(unsafe.Sizeof(AuditLog{})) - int32(unsafe.Sizeof(""))
		if int32(len(buf)) < logHdrlen {
			log.Warnf("GetAuditLog buf too short: %v", len(buf))
			continue
		}
		adtLog := *(*AuditLog)(unsafe.Pointer(&buf[0]))
		if int32(len(buf)) < int32(logHdrlen+adtLog.ObjLen) {
			log.Warnf("GetAuditLog buf too short: %v", len(buf))
			continue
		}
		adtLog.Path = string(buf[logHdrlen : logHdrlen+adtLog.ObjLen])
		log.Warnf("adtLog: %++v", adtLog)
		auditLogChan <- &adtLog
	}
}

func updateWhiteListToKern(fd int, id, hash, name []byte, add bool) error {
	if id == nil || hash == nil {
		log.Warnf("param is nil")
		return os.ErrInvalid
	}

	if len(hash) > WL_HASH_SIZE || len(id) > ID_MAX_SIZE {
		log.Warnf("param len err: %v, %v", len(hash), len(id))
		return os.ErrInvalid
	}

	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	var realHash [WL_HASH_SIZE]byte
	copy(realHash[:], hash)
	var namelen int32
	if name != nil {
		namelen = int32(len(name))
	}

	pad := make([]byte, 4)

	buf := new(bytes.Buffer)
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, realHash) != nil ||
		binary.Write(buf, localEndian, namelen) != nil ||
		binary.Write(buf, localEndian, pad) != nil ||
		binary.Write(buf, localEndian, name) != nil {
		log.Warnf("updateWhiteListToKern to []byte err")
		return os.ErrInvalid
	}

	currentLen := WL_HASH_SIZE + 4 + 4 + len(name)
	padAfterName := (8 - (currentLen % 8)) % 8
	if padAfterName > 0 {
		padName := make([]byte, padAfterName)
		if binary.Write(buf, localEndian, padName) != nil {
			log.Warnf("updateWhiteListToKern to []byte err")
			return os.ErrInvalid
		}
	}

	var msgtype uint16
	if add {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_WL, NLMSG_ACTION_TYPE_ADD)
	} else {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_WL, NLMSG_ACTION_TYPE_DEL)
	}

	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func updateProcListToKern(fd int, id, hash, path []byte, add bool) error {
	if id == nil || hash == nil {
		log.Warnf("param is nil")
		return os.ErrInvalid
	}
	if len(hash) > WL_HASH_SIZE || len(id) > ID_MAX_SIZE {
		log.Warnf("param len err: %v, %v", len(hash), len(id))
		return os.ErrInvalid
	}

	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	var realHash [WL_HASH_SIZE]byte
	copy(realHash[:], hash)

	var pathLen int32
	if path != nil {
		pathLen = int32(len(path))
	}

	pad := make([]byte, 4)
	buf := new(bytes.Buffer)
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, realHash) != nil ||
		binary.Write(buf, localEndian, pathLen) != nil ||
		binary.Write(buf, localEndian, pad) != nil ||
		binary.Write(buf, localEndian, path) != nil {
		log.Warnf("updateProcListToKern to []byte err")
		return os.ErrInvalid
	}

	currentLen := WL_HASH_SIZE + 4 + 4 + len(path)
	padAfter := (8 - (currentLen % 8)) % 8
	if padAfter > 0 {
		padBytes := make([]byte, padAfter)
		if binary.Write(buf, localEndian, padBytes) != nil {
			log.Warnf("updateProcListToKern to []byte err")
			return os.ErrInvalid
		}
	}

	var msgtype uint16
	if add {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_PL, NLMSG_ACTION_TYPE_ADD)
	} else {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_PL, NLMSG_ACTION_TYPE_DEL)
	}

	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func freeWhiteListToKern(fd int, id []byte, who int) error {
	if id == nil || len(id) > ID_MAX_SIZE {
		return os.ErrInvalid
	}

	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	buf := new(bytes.Buffer)
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, [WL_HASH_SIZE]byte{}) != nil ||
		binary.Write(buf, localEndian, int32(0)) != nil ||
		binary.Write(buf, localEndian, []byte{}) != nil {
		log.Warnf("freeWhiteListToKern to []byte err")
		return os.ErrInvalid
	}

	msgtype := setNlmsgType(NLMSG_COM_TYPE_REQUEST, who, NLMSG_ACTION_TYPE_FREE)

	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func freeProcListToKern(fd int, id []byte) error {
	if id == nil || len(id) > ID_MAX_SIZE {
		return os.ErrInvalid
	}
	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	buf := new(bytes.Buffer)
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, [WL_HASH_SIZE]byte{}) != nil ||
		binary.Write(buf, localEndian, int32(0)) != nil ||
		binary.Write(buf, localEndian, []byte{}) != nil {
		log.Warnf("freeProcListToKern to []byte err")
		return os.ErrInvalid
	}
	msgtype := setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_PL, NLMSG_ACTION_TYPE_FREE)
	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func CleanProcList(containerId string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	_ = freeProcListToKern(fd, []byte(containerId))
	deinitKsimc(fd)
	return nil
}

func setFileAccessToKern(fd int, id, filePath []byte, add bool) error {
	if id == nil || filePath == nil || len(id) > ID_MAX_SIZE {
		return os.ErrInvalid
	}

	buf := new(bytes.Buffer)
	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, int32(len(filePath))) != nil ||
		binary.Write(buf, localEndian, int32(0)) != nil ||
		binary.Write(buf, localEndian, filePath) != nil {
		log.Warnf("setFileAccessToKern to []byte err")
		return os.ErrInvalid
	}

	currentLen := 4 + 4 + len(filePath)
	padAfterName := (8 - (currentLen % 8)) % 8
	if padAfterName > 0 {
		padName := make([]byte, padAfterName)
		if binary.Write(buf, localEndian, padName) != nil {
			log.Warnf("setFileAccessToKern to []byte err")
			return os.ErrInvalid
		}
	}

	var msgtype uint16
	if add {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_AC, NLMSG_ACTION_TYPE_ADD)
	} else {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_AC, NLMSG_ACTION_TYPE_DEL)
	}

	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func setNProcAccess(fd int, id, filePath []byte, add bool) error {
	if id == nil || filePath == nil || len(id) > ID_MAX_SIZE {
		return os.ErrInvalid
	}

	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	pad := make([]byte, 4)
	buf := new(bytes.Buffer)
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, int32(len(filePath))) != nil ||
		binary.Write(buf, localEndian, pad) != nil ||
		binary.Write(buf, localEndian, filePath) != nil {
		log.Warnf("setNProcAccess to []byte err")
		return os.ErrInvalid
	}

	currentLen := 4 + 4 + len(filePath)
	padAfterName := (8 - (currentLen % 8)) % 8
	if padAfterName > 0 {
		padName := make([]byte, padAfterName)
		if binary.Write(buf, localEndian, padName) != nil {
			log.Warnf("setNProcAccess to []byte err")
			return os.ErrInvalid
		}
	}

	var msgtype uint16
	if add {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_NET, NLMSG_ACTION_TYPE_ADD)
	} else {
		msgtype = setNlmsgType(NLMSG_COM_TYPE_REQUEST, NLMSG_FUNC_TYPE_NET, NLMSG_ACTION_TYPE_DEL)
	}

	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func setStatusToKern(fd int, id []byte, who int, enabled bool) error {
	if id == nil || len(id) > ID_MAX_SIZE {
		return os.ErrInvalid
	}

	buf := new(bytes.Buffer)

	var realID [ID_MAX_SIZE]byte
	copy(realID[:], id)
	var isOn int32
	if enabled {
		isOn = 1
	}
	if binary.Write(buf, localEndian, realID) != nil ||
		binary.Write(buf, localEndian, isOn) != nil {
		log.Warnf("to []byte err")
		return os.ErrInvalid
	}

	msgtype := setNlmsgType(NLMSG_COM_TYPE_REQUEST, who, NLMSG_ACTION_TYPE_ENABLED)

	return sendKsimcPolicy(fd, buf.Bytes(), msgtype)
}

func UpdateNprocProtection(containerId string, enable bool, addfilePath []string, delfilePath []string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	defer deinitKsimc(fd)

	for _, addfile := range addfilePath {
		filePath := strings.TrimSpace(addfile)
		if err := setNProcAccess(fd, []byte(containerId), []byte(filePath), true); err != nil {
			log.Warnf("add %v NProc file(%v) access err: %v", containerId, filePath, err)
		}
	}

	if err := setStatusToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_NET, enable); err != nil {
		log.Warnf("set %v white list status([%v]) err: %v", containerId, enable, err)
	}

	for _, delfile := range delfilePath {
		filePath := strings.TrimSpace(delfile)
		if err := setNProcAccess(fd, []byte(containerId), []byte(filePath), false); err != nil {
			log.Warnf("del %v NProc file(%v) access err: %v", containerId, filePath, err)
		}
	}

	return nil
}

func UpdateWhiteList(containerId string, enable bool, add []string, del []string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	defer deinitKsimc(fd)

	for _, v := range add {
		decoded, err := hex.DecodeString(v)
		if err != nil {
			log.Warnf("decode %v err: %v", v, err)
			continue
		}
		if err := updateWhiteListToKern(fd, []byte(containerId), decoded, []byte{}, true); err != nil {
			log.Warnf("add %v white list ([%v]) err: %v", containerId, v, err)
		}
	}

	if err := setStatusToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_WL, enable); err != nil {
		log.Warnf("set %v white list status([%v]) err: %v", containerId, enable, err)
	}

	for _, v := range del {
		decoded, err := hex.DecodeString(v)
		if err != nil {
			log.Warnf("decode %v err: %v", v, err)
			continue
		}
		if err := updateWhiteListToKern(fd, []byte(containerId), decoded, []byte{}, false); err != nil {
			log.Warnf("del %v white list ([%v]) err: %v", containerId, v, err)
		}
	}

	return nil
}

func UpdateProcList(containerId string, enable bool, add []ProcListEntry, del []ProcListEntry, clear bool) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	defer deinitKsimc(fd)

	if clear {
		if err := freeProcListToKern(fd, []byte(containerId)); err != nil {
			log.Warnf("free %v proc list err: %v", containerId, err)
		}
	}

	for _, e := range add {
		decoded, err := hex.DecodeString(strings.TrimSpace(e.HashHex))
		if err != nil {
			log.Warnf("decode %v err: %v", e.HashHex, err)
			continue
		}
		if err := updateProcListToKern(fd, []byte(containerId), decoded, []byte(e.Path), true); err != nil {
			log.Warnf("add %v proc list ([%v] %v) err: %v", containerId, e.HashHex, e.Path, err)
		}
	}

	if err := setStatusToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_PL, enable); err != nil {
		log.Warnf("set %v proc list status([%v]) err: %v", containerId, enable, err)
	}

	for _, e := range del {
		decoded, err := hex.DecodeString(strings.TrimSpace(e.HashHex))
		if err != nil {
			log.Warnf("decode %v err: %v", e.HashHex, err)
			continue
		}
		if err := updateProcListToKern(fd, []byte(containerId), decoded, []byte(e.Path), false); err != nil {
			log.Warnf("del %v proc list ([%v] %v) err: %v", containerId, e.HashHex, e.Path, err)
		}
	}

	return nil
}

func CleanWhiteList(containerId string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	_ = freeWhiteListToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_WL)
	deinitKsimc(fd)
	return nil
}

func UpdateFileAccess(containerId string, enable bool, addfilePath []string, delfilePath []string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	defer deinitKsimc(fd)

	for _, filePath := range addfilePath {
		if err := setFileAccessToKern(fd, []byte(containerId), []byte(filePath), true); err != nil {
			log.Warnf("add %v file(%v) access err: %v", containerId, filePath, err)
		}
	}

	if err := setStatusToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_AC, enable); err != nil {
		log.Warnf("set %v file access status(%v) err: %v", containerId, enable, err)
	}

	for _, filePath := range delfilePath {
		if err := setFileAccessToKern(fd, []byte(containerId), []byte(filePath), false); err != nil {
			log.Warnf("del %v file(%v) access err: %v", containerId, filePath, err)
		}
	}

	return nil
}

func CleanFileAccess(containerId string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		return err
	}
	_ = freeWhiteListToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_AC)
	deinitKsimc(fd)
	return nil
}

func CleanNProcRule(containerId string) error {
	fd, err := initKsimcPolicy()
	if err != nil {
		log.Warnf("initKsimcPolicy() err: %v", err)
		return err
	}
	_ = freeWhiteListToKern(fd, []byte(containerId), NLMSG_FUNC_TYPE_NET)
	deinitKsimc(fd)
	return nil
}

func CleanAll(containerID string, force bool) error {
	err := CleanFileAccess(containerID)
	if err != nil {
		log.Warnf("%v CleanFileAccess: %v", containerID, err)
		if !force {
			return err
		}
	}

	err = CleanWhiteList(containerID)
	if err != nil {
		log.Warnf("%v CleanWhiteList: %v", containerID, err)
	}

	err = CleanNProcRule(containerID)
	if err != nil {
		log.Warnf("%v CleanNProcRule: %v", containerID, err)
	}

	err = CleanProcList(containerID)
	if err != nil {
		log.Warnf("%v CleanProcList: %v", containerID, err)
	}

	return err
}
