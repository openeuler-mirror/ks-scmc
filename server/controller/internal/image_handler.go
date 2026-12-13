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

	return r.ChunkData, nil
}

func (s ImageUpdateStream) Context() context.Context {
	return s.ss.Context()
}

type ImageServer struct {
	pb.UnimplementedImageServer
}

func (s *ImageServer) noticeAgentSync(removes []string, newImg *db.ImageInfo) {
	nodes, err := db.ListNodes()
	if err != nil {
		log.Errorf("db.ListNodes err=%v", err)
		return
	}

	loads := []*pb.LoadInfo{}
	if newImg != nil {
		loads = append(loads, &pb.LoadInfo{
			ImageId: newImg.ImageId,
			Path:    newImg.FilePath,
			Tag:     newImg.Name + ":" + newImg.Version,
		})
	}

	// 遍历各节点通过ImagePull拉取镜像
	for _, n := range nodes {
		conn, err := GetAgentConn(n.Address)
		if err != nil {
			continue
		}

		req := pb.AgentSyncRequest{
			ToRemove: removes,
			ToLoad:   loads,
		}

		req.Uuid = n.UUID
		if _, err = pb.NewImageClient(conn).AgentSync(context.Background(), &req); err != nil {
			log.Warnf("AgentSync req=%+v node=%+v err=%v", &req, n, err)
		} else {
			log.Debugf("AgentSync req=%+v node=%+v OK", &req, n)
		}
	}
}

func (s *ImageServer) noticeNewImage(i *db.ImageInfo) {
	if i.VerifyStatus == db.VerifyPass && i.ApprovalStatus == db.ApprovalPass {
		go func() {
			s.noticeAgentSync(nil, i)
		}()
	}
}

func (s *ImageServer) uploadCheckMetadata(md *pb.UploadInfo) error {
	if md == nil {
		return rpc.ErrInvalidArgument
	} else if md.Size == 0 {
		return rpc.ErrInvalidArgument
	} else if md.Size > imageMaxSize() {
		return rpc.ErrImageSize(float64(imageMaxSize()))
	} else if !args.ImageName.Check(md.Name) {
		return status.Errorf(codes.InvalidArgument, "镜像名参数错误")
	} else if !args.ImageVersion.Check(md.Version) {
		return status.Errorf(codes.InvalidArgument, "镜像版本参数错误")
	} else if !args.ImageDesc.Check(md.Description) {
		return status.Errorf(codes.InvalidArgument, "镜像描述参数错误")
	}

	// 检查磁盘剩余空间
	imageDirPath := imageDir()
	availableSpace, err := getAvailableDiskSpace(imageDirPath)
	if err != nil {
		log.Warnf("Get disk space failed: %v", err)
	} else if uint64(md.Size) > availableSpace {
		return rpc.ErrInsufficientDiskSpace(float64(md.Size), float64(availableSpace))
	}
	return nil
}

func (s *ImageServer) updateCheckMetadata(md *pb.UploadInfo) error {
	if md == nil {
		return rpc.ErrInvalidArgument
	} else if !args.ImageDesc.Check(md.Description) {
		return status.Errorf(codes.InvalidArgument, "镜像描述参数错误")
	}

	if md.Size > 0 && md.Size > imageMaxSize() {
		return rpc.ErrImageSize(float64(imageMaxSize()))
	}

	return nil
}

func isLocalIP(targetIP string) bool {
	targetIP = strings.ToLower(targetIP)
	localIPs, err := common.GetAllIPs()
	if err != nil {
		return false
	}
	for _, ip := range localIPs {
		if strings.ToLower(ip) == targetIP {
			return true
		}
	}
	return false
}

func (s *ImageServer) insertAlarmLog(detail string) {
	var r []*db.WarnLog

	nameStr := "vip"
	ipStr := common.GetVIPAddr()
	id := int64(0)

	nodes, err := db.ListNodes()
	if err == nil {
		for _, n := range nodes {
			if isLocalIP(n.Address) {
				id = n.ID
				nameStr = n.Name
				ipStr = n.Address
			}
		}
	}

	r = append(r, &db.WarnLog{
		NodeId:      id,
		NodeInfo:    fmt.Sprintf("%s (%s)", nameStr, ipStr),
		EventType:   int64(logging.EVENT_TYPE_UPLOAD_IMAGE),
		EventModule: int64(logging.EVENT_MODULE_NODE),
		Detail:      detail,
	})

	warnlog.Create(r)
}

func (s *ImageServer) receiveImageFile(securitySwitch bool, img *db.ImageInfo, stream ImageFileStream) (*ImageFile, error) {
	f, err := NewImageFile(img.Name, img.Version, img.FileSize)
	if err != nil {
		log.Errorf("NewImageFile err=%v", err)
		return nil, rpc.ErrInternal
	}

	if err := f.ReadStream(stream); err != nil {
		f.Destroy()
		log.Errorf("Write stream data to image file err=%v", err)
		errStr := "镜像异常"
		if strings.HasSuffix(err.Error(), "no space left on device") {
			errStr = "磁盘空间不足"
		}
		return nil, status.Errorf(codes.InvalidArgument, "读写镜像数据失败：%s", errStr)
	}

	// 不校验 SHA256
	/*
		// verify sha256 checksum
		sum := f.SHA256()
		if (sum != img.CheckSum {
			f.Destroy()
			log.Warnf("File sha256sum=%v expected=%v, not match", sum, img.CheckSum)
			detail := fmt.Sprintf("%s 镜像非法,验证失败", img.Name)
			s.insertAlarmLog(detail)
			return nil, status.Error(codes.InvalidArgument, "CHECKSUM匹配失败")
		}
	*/
	// verify signature if neccessary
	// 签名已内置于镜像文件中
	err = f.VerifyEmbeddedSignature()
	if err != nil {
		if err == tarsign.ErrNoFooter || err == tarsign.ErrMagicMismatch {
			img.VerifyStatus = db.VerifyFail
			log.Warnf("镜像未包含签名，请使用 ks-scmc-sign 签名后上传")
		} else if err == tarsign.ErrDigestMismatch || err == tarsign.ErrBadStructure || err == tarsign.ErrVerifyFailed {
			img.VerifyStatus = db.VerifyFail
		} else {
			img.VerifyStatus = db.VerifyAbnormal
		}
		log.Warnf("Verify embedded signature err=%v", err)
	} else {
		img.VerifyStatus = db.VerifyPass
	}

	// 若验签通过，尝试读取镜像内嵌签名元数据中的 BinaryHashes 并落到 ImageInfo 中持久化
	if img.VerifyStatus == db.VerifyPass {
		meta, err := tarsign.Info(f.Path())
		if err == nil && meta != nil && len(meta.BinaryHashes) > 0 {
			if b, e := json.Marshal(meta.BinaryHashes); e == nil {
				img.BinaryHashes = string(b)
			} else {
				log.Warnf("marshal BinaryHashes failed: %v", e)
			}
		}
	}

	// 根据安全开关判断是否需要审批
	if securitySwitch {
		img.ApprovalStatus = db.ApprovalWait
	} else {
		img.ApprovalStatus = db.ApprovalPass
	}

	// 校验不通过, 审批默认设置为不通过
	if img.VerifyStatus != db.VerifyPass {
		img.RejectReason = "镜像校验未通过，未进入审批环节"
		img.ApprovalStatus = db.ApprovalReject
	}

	if img.VerifyStatus != db.VerifyPass {
		detail := fmt.Sprintf("%s 镜像非法,验证失败", img.Name)
		s.insertAlarmLog(detail)
	}

	img.FilePath = f.Path()
	img.ImageId = f.DockerID()

	f.Close()
	return f, nil
}

func (s *ImageServer) List(ctx context.Context, in *pb.ListRequest) (*pb.ListReply, error) {
	if in.NodeId <= 0 {
		images, err := db.ListImages()
		if err != nil {
			log.Warnf("Failed to get images list: %v", err)
			return nil, rpc.ErrInternal
		}

		var reply pb.ListReply
		for _, i := range images {
			if i.ApprovalStatus != db.ApprovalPass {
				continue
			}
			reply.Images = append(reply.Images, &pb.ImageInfo{
				Name: i.Name + ":" + i.Version,
				Repo: i.Name,
				Tag:  i.Version,
				Size: i.FileSize,
			})
		}

		return &reply, nil
	}

	// 如果指定了 node_id，查询该节点上的实际镜像
	n, err := db.QueryNodeByID(in.NodeId)
	if err != nil {
		if err == db.ErrRecordNotFound {
			log.Warnf("Node not found: nodeId=%d", in.NodeId)
			return nil, rpc.ErrNotFound
		}
		log.Warnf("Failed to query node: nodeId=%d, err=%v", in.NodeId, err)
		return nil, rpc.ErrDatabaseFail
	}

	conn, err := GetAgentConn(n.Address)
	if err != nil {
		log.Warnf("Failed to get agent connection: nodeId=%d, address=%s, err=%v", in.NodeId, n.Address, err)
		return nil, rpc.ErrInternal
	}

	// 调用 Agent 的 List 方法，获取该节点上的实际镜像列表
	log.Debugf("Querying images from agent: nodeId=%d, address=%s", in.NodeId, n.Address)
	return pb.NewImageClient(conn).List(ctx, in)
}

func (s *ImageServer) ListDBEx(Address string) (*pb.ListDBReply, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()

	conn, err := getAgentConn(Address)
	if err != nil {
		log.Warnf("ListDBEx getAgentConn err: %v", err)
		return nil, rpc.ErrInternal
	}

	originalReply, err := pb.NewImageClient(conn).ListDB(ctx, &pb.ListDBRequest{})
	if err != nil {
		return nil, err
	}

	newReply := &pb.ListDBReply{}
	newReply.Images = make([]*pb.ImageDBInfo, 0, len(originalReply.Images))
	for _, img := range originalReply.Images {
		newImg := &pb.ImageDBInfo{
			Id:             img.Id,
			Name:           img.Name,
			Version:        img.Version,
			Description:    img.Description,
			VerifyStatus:   img.VerifyStatus,
			ApprovalStatus: img.ApprovalStatus,
			Size:           img.Size,
			UpdateAt:       img.UpdateAt,
			RejectReason:   img.RejectReason,
			LoadStatus:     img.LoadStatus,
			NodeName:       Address,
		}
		newReply.Images = append(newReply.Images, newImg)
	}

	return newReply, nil
}

func (s *ImageServer) ListDB(ctx context.Context, in *pb.ListDBRequest) (*pb.ListDBReply, error) {
	uid, ok := auth.UserIDFromContext(ctx)
	if ok {
		u, err := db.QueryUserByID(uid)
		if err != nil {
			log.Warnf("query user_id=%v err=%v", uid, err)
			return nil, rpc.ErrDatabaseFail
		} else if u == nil {
			log.Warnf("query user_id=%v not exist", uid)
			return nil, rpc.ErrInternal
		}

		if strings.TrimSpace(u.Username) == "secadm" {
			return s.ListDBSec(ctx, in)
		}
	}

	nodes, err := db.ListNodes()
	if err != nil {
		log.Warnf("Failed to list node images: %v", err)
		return nil, rpc.ErrInternal
	}

	if len(nodes) == 0 {
		return &pb.ListDBReply{}, nil
	}

	var wg sync.WaitGroup
	resultCh := make(chan *pb.ListDBReply, len(nodes))
	errCh := make(chan error, len(nodes))

	wg.Add(len(nodes))
	for _, n := range nodes {
		node := n
		go func() {
			defer wg.Done()
			reply, err := s.ListDBEx(node.Address)
			if err != nil {
				log.Warnf("ListDBEx for node %s err: %v", node.Address, err)
				errCh <- err
				return
			}
			resultCh <- reply
		}()
	}

	go func() {
		wg.Wait()
		close(resultCh)
		close(errCh)
	}()

	var finalReply pb.ListDBReply
	var hasError bool
	for reply := range resultCh {
		finalReply.Images = append(finalReply.Images, reply.Images...)
	}

	for err := range errCh {
		if err != nil {
			hasError = true
			log.Warnf("One or more nodes failed to get images: %v", err)
		}
	}

	if hasError {
		log.Warnf("Some nodes failed. but returning available images")
	}

	return &finalReply, nil
}

func (s *ImageServer) ListDBSec(ctx context.Context, in *pb.ListDBRequest) (*pb.ListDBReply, error) {
	images, err := db.ListImages()
	if err != nil {
		log.Warnf("Failed to get images list: %v", err)
		return nil, rpc.ErrInternal
	}

	var reply pb.ListDBReply
	for _, i := range images {
		reply.Images = append(reply.Images, &pb.ImageDBInfo{
			Id:             i.ID,
			Name:           i.Name,
			Version:        i.Version,
			Description:    i.Description,
			VerifyStatus:   i.VerifyStatus,
			ApprovalStatus: i.ApprovalStatus,
			Size:           i.FileSize,
			UpdateAt:       i.UpdatedAt,
			RejectReason:   i.RejectReason,
		})
	}

	return &reply, nil
}

func (s *ImageServer) Upload(stream pb.Image_UploadServer) error {
	// 镜像大小 版本 描述 签名(如果有)等信息在第一个数据包
	req, err := stream.Recv()
	if err != nil {
		log.Errorf("Receive image metadata, err=%v", err)
		return status.Error(codes.InvalidArgument, "读取参数失败")
	}

	if err := s.uploadCheckMetadata(req.Info); err != nil {
		log.Warnf("uploadCheckMetadata req: %+v, err: %v", req, err)
		return err
	}

	i, err := db.QueryImageByNameVersion(req.Info.Name, req.Info.Version)
	if err != nil {
		log.Errorf("Check duplicate image, err=%v", err)
		return rpc.ErrDatabaseFail
	} else if i != nil {
		return status.Error(codes.InvalidArgument, "镜像版本已存在")
	}

	ss, err := db.GetSecuritySwitch()
	if err != nil {
		log.Errorf("db.GetSecuritySwitch err=%v", err)
		return rpc.ErrInternal
	}

	img := db.ImageInfo{
		Name:        req.Info.Name,
		Version:     req.Info.Version,
		Description: req.Info.Description,
		FileSize:    req.Info.Size,
		CheckSum:    req.Info.Checksum,
	}

	f, err := s.receiveImageFile(ss, &img, ImageUploadStream{stream})
	if err != nil {
		return err
	}

	id, err := db.CreateImage(&img)
	if err != nil {
		log.Errorf("db.CreateImage data=%+v err=%v", img, err)
		f.Destroy()
		return rpc.ErrInternal
	}
	_ = db.UpsertRuntimeAuditImageTarget(id, db.ImageAuditDisplay(img.Name, img.Version))

	s.noticeNewImage(&img)
	stream.SendAndClose(&pb.UploadReply{ImageId: id})
	return nil
}

// 更新镜像文件 文件签名信息 描述信息
func (s *ImageServer) Update(stream pb.Image_UpdateServer) error {
	req, err := stream.Recv()
	if err != nil {
		log.Errorf("Receive image metadata, err=%v", err)
		return status.Error(codes.InvalidArgument, "读取参数失败")
	}

	if err := s.updateCheckMetadata(req.Info); err != nil {
		log.Warnf("updateCheckMetadata req: %+v, err: %v", req, err)
		return err
	}

	img, err := db.QueryImageByID(req.ImageId)
	if err != nil {
		log.Errorf("Query image id=%v err=%v", req.ImageId, err)
		return rpc.ErrDatabaseFail
	} else if img == nil {
		return status.Error(codes.InvalidArgument, "镜像不存在")
	}

	img.Description = req.Info.Description
	if req.Info.Size <= 0 {
		if err = db.UpdateImage(img); err != nil {
			log.Errorf("db.UpdateImage data=%+v err=%v", img, err)
			return rpc.ErrDatabaseFail
		}
		_ = db.UpsertRuntimeAuditImageTarget(img.ID, db.ImageAuditDisplay(img.Name, img.Version))
		stream.SendAndClose(&pb.UpdateReply{})
		return nil
	}

	// update image file
	ss, err := db.GetSecuritySwitch()
	if err != nil {
		log.Errorf("Get security switch status, err=%v", err)
		return rpc.ErrInternal
	}
	if ss && img.ApprovalStatus == db.ApprovalPass {
		return status.Error(codes.InvalidArgument, "镜像已审批，禁止更新镜像文件")
	}

	oldFile := img.FilePath
	img.FileSize = req.Info.Size
	img.CheckSum = req.Info.Checksum

	f, err := s.receiveImageFile(ss, img, ImageUpdateStream{stream})
	if err != nil {
		return err
	}

	if err := db.UpdateImage(img); err != nil {
		log.Errorf("db.UpdateImage data=%+v err=%v", img, err)
		f.Destroy()
		return rpc.ErrDatabaseFail
	}
	_ = db.UpsertRuntimeAuditImageTarget(img.ID, db.ImageAuditDisplay(img.Name, img.Version))

	os.Remove(oldFile) // remove old image file
	s.noticeNewImage(img)
	stream.SendAndClose(&pb.UpdateReply{})
	return nil
}

func (s *ImageServer) Download(in *pb.DownloadRequest, stream pb.Image_DownloadServer) error {
	img, err := db.QueryImageByID(in.ImageId)
	if err != nil {
		return rpc.ErrInternal
	} else if img == nil {
		return rpc.ErrNotFound
	}

	f, err := os.Open(img.FilePath)
	if err != nil {
		log.Errorf("Open file=%v err=%v", img.FilePath, err)
		return rpc.ErrInternal
	}
	defer f.Close()

	/* 获取扩展名, 否则下载的文件无扩展名 */
	trimmed := strings.TrimSpace(img.FilePath)
	ext := filepath.Ext(trimmed)

	reply := pb.DownloadReply{
		Info: &pb.UploadInfo{
			Name:     img.Name,
			Version:  img.Version,
			Type:     ext,
			Checksum: img.CheckSum,
			Size:     img.FileSize,
		},
		ChunkData: img.Signature, // 如果有 签名数据一起返回
	}

	if err := stream.Send(&reply); err != nil {
		log.Errorf("Send image metadata, err=%v", err)
		return rpc.ErrInternal
	}

	r := bufio.NewReader(f)
	buf := make([]byte, 64*1024)
	for {
		n, err := r.Read(buf)
		if err != nil {
			if err == io.EOF {
				break
			}
			log.Infof("Read image file=%+v err=%v", f, err)
			return rpc.ErrInternal
		}

		if err = stream.Send(&pb.DownloadReply{ChunkData: buf[:n]}); err != nil {
			log.Infof("Send image file chunk err=%v", err)
			return rpc.ErrInternal
		}
	}

	return nil
}

func (s *ImageServer) Approve(ctx context.Context, in *pb.ApproveRequest) (*pb.ApproveReply, error) {
	i, err := db.QueryImageByID(in.ImageId)
	if err != nil {
		if err == db.ErrRecordNotFound {
			return nil, status.Errorf(codes.NotFound, "镜像不存在")
		}
		return nil, rpc.ErrDatabaseFail
	}

	if in.Approve {
		if i.VerifyStatus != db.VerifyPass {
			return nil, status.Errorf(codes.FailedPrecondition, "镜像校验未通过，无法审批通过")
		}
		i.ApprovalStatus = db.ApprovalPass
	} else {
		if in.RejectReason == "" && i.VerifyStatus == db.VerifyPass {
			return nil, status.Errorf(codes.InvalidArgument, "参数错误：拒绝原因不能为空")
		}
		i.ApprovalStatus = db.ApprovalReject
	}
	i.RejectReason = in.RejectReason

	if err := db.UpdateImage(i); err != nil {
		log.Infof("Approve image=%+v err=%v", i, err)
		return nil, rpc.ErrDatabaseFail
	}
	_ = db.UpsertRuntimeAuditImageTarget(i.ID, db.ImageAuditDisplay(i.Name, i.Version))

	s.noticeNewImage(i)
	return &pb.ApproveReply{}, nil
}

func (s *ImageServer) Remove(ctx context.Context, in *pb.RemoveRequest) (*pb.RemoveReply, error) {
	images, err := db.QueryImageByIDs(in.ImageIds)
	if err != nil {
		log.Infof("DB query image info err=%v", err)
		return nil, rpc.ErrDatabaseFail
	}
	for _, i := range images {
		if i != nil {
			_ = db.UpsertRuntimeAuditImageTarget(i.ID, db.ImageAuditDisplay(i.Name, i.Version))
		}
	}

	imgs, err := db.RemoveImages(in.ImageIds)
	if err != nil {
		return nil, rpc.ErrDatabaseFail
	}
	for _, id := range in.ImageIds {
		_ = db.MarkRuntimeAuditImageDeleted(id)
	}

	for _, i := range imgs {
		if len(i.FilePath) > 0 {
			err := os.Remove(i.FilePath)
			log.Infof("Remove image file path=%v err=%v", i.FilePath, err)
		}
	}

	go func() {
		var toRemove []string
		for _, i := range images {
			toRemove = append(toRemove, i.Name+":"+i.Version)
		}
		s.noticeAgentSync(toRemove, nil)
	}()

	return &pb.RemoveReply{}, nil
}
