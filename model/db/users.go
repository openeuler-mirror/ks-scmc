package db

import (
	"context"
	"errors"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	// "gorm.io/gorm/clause"

	"scmc/common"
)

type UserInfo struct {
	ID         int64 `gorm:"primaryKey"`
	Username   string
	RealName   string
	PasswordEn string
	IsActive   bool
	IsEditable bool
	RoleID     int64
	FailCnt    int32
	LockUntil  int64
	CreatedAt  int64 `gorm:"autoCreateTime"`
	UpdatedAt  int64 `gorm:"autoUpdateTime"`
}

func (UserInfo) TableName() string {
	return "user_infos"
}

func (u *UserInfo) CheckPassword(input string) error {
	return bcrypt.CompareHashAndPassword([]byte(u.PasswordEn), []byte(input))
}

func (u *UserInfo) UpdatePassword(newPassword string) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	u.PasswordEn = newPassword
	result := db.Save(u)
	return result.Error
}

func (u *UserInfo) TryLock() error {
	db, err := getConn()
	if err != nil {
		return err
	}

	u.FailCnt++
	if u.FailCnt >= 3 {
		t := time.Now().Add(time.Minute * 5)
		u.LockUntil = t.Unix()
		log.Infof("user=%s failcount=%v lock until=%v", u.Username, u.FailCnt, t)
	}
	result := db.Save(u)
	return result.Error
}

type UserSession struct {
	ID         int64
	UserID     int64
	SessionKey string // UUID
	Source     string
	ExpiredAt  int64
	CreatedAt  int64 `gorm:"autoCreateTime"`
	UpdatedAt  int64 `gorm:"autoUpdateTime"`
}

type UserRoleInfo struct {
	UserInfo
	PermsJSON []*Perm `gorm:"serializer:json"`
}

func (UserRoleInfo) TableName() string {
	return "user_infos"
}

type UserLoginFail struct {
	ID        int64
	UserID    int64
	Source    string
	FailCnt   int32
	LockUntil int64
	CreatedAt int64 `gorm:"autoCreateTime"`
	UpdatedAt int64 `gorm:"autoUpdateTime"`
}

func (UserLoginFail) TableName() string {
	return "user_login_fails"
}

// 查询用户是否被锁了
func CheckUserLoginFail(userID int64, source string) (*UserLoginFail, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var userloginfail UserLoginFail
	result := db.Where("user_id = ? AND source = ?", userID, source).First(&userloginfail)
	if result.Error != nil {
		log.Warn("CheckUserLocked db error: ", result.Error)
		return nil, result.Error
	}

	if result.RowsAffected == 0 {
		return nil, nil
	}
	return &userloginfail, nil
}

// 删除被锁的用户记录
func RemoveUserLoginFail(userID int64, source string) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	result := db.Where("user_id = ? AND source = ?", userID, source).Delete(&UserLoginFail{})
	if result.Error != nil {
		log.Warnf("RemoveUserLocked user_id=%v error=%v", userID, result.Error)
		return result.Error
	}

	if result.RowsAffected < 1 {
		log.Infof("RemoveUserLocked user_id=%v source=%s affected rows=%d (no record deleted)",
			userID, source, result.RowsAffected)
	}

	return nil
}

// 更新记录
func UpdateLoginFailCount(userID int64, source string) error {
	if userID <= 0 || source == "" {
		return errors.New("userID或source不能为空")
	}

	db, err := getConn()
	if err != nil {
		return err
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		var o UserLoginFail
		if err := tx.Where("user_id = ? AND source = ?", userID, source).First(&o).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				failRecord := UserLoginFail{
					UserID:  userID,
					Source:  source,
					FailCnt: 1,
				}
				return tx.Create(&failRecord).Error
			}
			return err
		}

		o.FailCnt += 1
		if o.FailCnt >= 3 {
			t := time.Now().Add(time.Minute * 5)
			o.LockUntil = t.Unix()
			log.Infof("user=%s failcount=%v source=%s lock until=%v", o.UserID, o.FailCnt, source, t)
		}
		return tx.Save(&o).Error
	})

	return err
}

func CreateUser(ctx context.Context, userInfo *UserInfo) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	if result := db.WithContext(ctx).Create(&userInfo); result.Error != nil {
		return translateError(result.Error)
	}

	return nil
}

func UpdateUser(ctx context.Context, userInfo *UserInfo) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	if result := db.WithContext(ctx).Save(userInfo); result.Error != nil {
		return result.Error
	}

	return nil
}

func RemoveUser(ctx context.Context, userId int64) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	if result := db.WithContext(ctx).Delete(&UserInfo{}, userId); result.Error != nil {
		return result.Error
	}

	return nil
}

func RemoveUsers(users []*UserInfo) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	result := db.Delete(&users)
	if result.Error != nil {
		log.Warnf("db delete users err=%v", err)
		return result.Error
	}

	return nil
}

func ListUser() ([]*UserInfo, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var users []*UserInfo
	result := db.Find(&users)
	if result.Error != nil {
		log.Warnf("db get users err=%v", err)
		return nil, translateError(result.Error)
	}

	return users, nil
}

func QueryUser(ctx context.Context, username string) (*UserInfo, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var userInfo UserInfo
	result := db.Where("username = ?", username).First(&userInfo)
	if result.Error != nil {
		log.Warn("QueryUser db error: ", result.Error)
		return nil, result.Error
	}

	if result.RowsAffected == 0 {
		return nil, nil
	}
	return &userInfo, nil
}

func QueryUserByID(id interface{}) (*UserInfo, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var userInfo UserInfo
	result := db.First(&userInfo, id)
	if result.Error != nil {
		log.Warn("QueryUserByID db error: ", result.Error)
		return nil, result.Error
	}

	log.Debugf("db query user: RowsAffected=%v", result.RowsAffected)
	if result.RowsAffected == 0 {
		return nil, nil
	}
	return &userInfo, nil
}

func QueryUsers(ids []int64) ([]*UserInfo, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var users []*UserInfo
	result := db.Find(&users, "id IN ?", ids)
	if result.Error != nil {
		log.Warn("QueryUsers db error: ", result.Error)
		return nil, result.Error
	}

	return users, nil
}

func CreateSession(u *UserInfo, sessionKey, source string) (old *UserSession, err error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		var o UserSession
		if err := tx.Where("user_id = ? AND source = ?", u.ID, source).First(&o).Error; err != nil {
			if err != gorm.ErrRecordNotFound {
				log.Errorf("query session user_id=%v: %v", u.ID, err)
				return translateError(err)
			}
		} else {
			now := time.Now().Unix()
			if o.ExpiredAt > now {
				old = &o
			}

			if err := tx.Delete(&o).Error; err != nil {
				log.Errorf("delete old session id=%v user_id=%v: %v", o.ID, u.ID, err)
				return translateError(err)
			}

			log.Debugf("delete old session id=%v (expired: %v) for user_id=%v source=%v",
				o.ID, o.ExpiredAt < now, u.ID, source)
		}

		sess := UserSession{
			UserID:     u.ID,
			SessionKey: sessionKey,
			Source:     source,
			ExpiredAt:  time.Now().Add(common.Config.Controller.SessionLiveDuration()).Unix(),
		}

		if err := tx.Create(&sess).Error; err != nil {
			log.Warnf("db create session for user_id=%v: %v", u.ID, err)
			return translateError(err)
		}

		RemoveUserLoginFail(u.ID, source)
		/*
			u.FailCnt = 0
			u.LockUntil = 0
			if err := tx.Save(u).Error; err != nil {
				log.Errorf("clear user=%v FailCnt/LockUntil: %v", u.ID, err)
				return err
			}

			err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "user_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"session_key", "source", "expired_at"}),
			}).Create(&sess).Error
			if err != nil {
				log.Warnf("db create session: %v", err)
				return err
			}
		*/
		log.Debugf("db create session %+v", sess)

		return nil
	})

	return old, err
}

func CheckUserSession(userID, sessionKey string) (*UserSession, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var (
		now = time.Now()
		s   UserSession
	)

	result := db.Where("user_id = ? AND session_key = ? AND expired_at > ?", userID, sessionKey, now.Unix()).First(&s)
	if err := result.Error; err != nil {
		if err != gorm.ErrRecordNotFound {
			log.Warnf("CheckUserSession user_id=%v error=%v", userID, err)
			return nil, err
		}
		return nil, nil
	}

	if now.Unix() > s.UpdatedAt {
		s.ExpiredAt = now.Add(common.Config.Controller.SessionLiveDuration()).Unix()
		s.UpdatedAt = now.Unix()
		if r := db.Save(&s); r.Error != nil {
			log.Warnf("CheckUserSession update session for user_id=%v error=%v", userID, r.Error)
		}
	}

	return &s, nil
}

func RemoveAllSessionsByUserID(userID interface{}) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	result := db.Where("user_id = ?", userID).Delete(&UserSession{})
	if result.Error != nil {
		log.Warnf("RemoveAllSessionsByUserID user_id=%v error=%v", userID, result.Error)
		return result.Error
	}

	if result.RowsAffected < 1 {
		/* 没有记录不影响，打印告警日志即可 */
		log.Warnf("RemoveAllSessionsByUserID user_id=%v affected rows=%d (no sessions found)", userID, result.RowsAffected)
	}

	log.Infof("RemoveAllSessionsByUserID user_id=%v deleted all sessions, total rows=%d", userID, result.RowsAffected)
	return nil
}

func RemoveSession(userID interface{}, sessionKey, source string) error {
	db, err := getConn()
	if err != nil {
		return err
	}

	/*
		now := time.Now().Unix()
		result := db.Model(UserSession{}).Where("user_id = ?", userID).
			Updates(map[string]interface{}{"session_key": "", "source": "", "expired_at": 0, "updated_at": now})
	*/
	result := db.Where("user_id = ? AND source = ?", userID, source).Delete(&UserSession{})
	if result.Error != nil {
		log.Warnf("RemoveSession user_id=%v error=%v", userID, result.Error)
		return result.Error
	}

	if result.RowsAffected < 1 {
		/* 没有记录不影响，打印告警日志即可 */
		log.Warnf("RemoveSession user_id=%v session=%s affected rows=%d", userID, sessionKey, result.RowsAffected)
	}

	return nil
}

func QuerySession(userID interface{}, sessionKey string) (*UserSession, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var data UserSession
	result := db.Where("user_id = ? AND session_key = ?", userID, sessionKey).First(&data)
	if err := result.Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		log.Warnf("QuerySession user_id=%v session_key=%v err=%v", userID, sessionKey, err)
		return nil, translateError(err)
	}
	return &data, nil
}

func QueryUserRole(userID interface{}) (*UserRoleInfo, error) {
	db, err := getConn()
	if err != nil {
		return nil, err
	}

	var r UserRoleInfo
	db.Model(&UserRoleInfo{}).Joins("LEFT JOIN user_roles ON user_infos.role_id = user_roles.id").
		Select("user_infos.*, user_roles.perms_json").First(&r, "user_infos.id = ?", userID)

	return &r, nil
}
