package dal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

var (
	db     *gorm.DB
	dbLock sync.Mutex
	// Verbose 打开后打印 SQL 日志。
	Verbose bool
)

// Init 打开（或创建）数据库并迁移表结构。
func Init(path string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建数据库目录失败: %v", err)
		}
	}
	logLevel := logger.Silent
	if Verbose {
		logLevel = logger.Info
	}
	handle, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: logger.Default.LogMode(logLevel),
	})
	if err != nil {
		return fmt.Errorf("打开数据库失败: %v", err)
	}
	db = handle

	// SQLite 单写者：WAL + 忙等待，避免并发写锁冲突。
	if err := db.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		return fmt.Errorf("设置 WAL 失败: %v", err)
	}
	if err := db.Exec("PRAGMA busy_timeout=5000").Error; err != nil {
		return fmt.Errorf("设置 busy_timeout 失败: %v", err)
	}
	if err := db.AutoMigrate(AllModels()...); err != nil {
		return fmt.Errorf("迁移表结构失败: %v", err)
	}
	return nil
}

// DB 返回数据库句柄（读操作用）。
func DB() *gorm.DB { return db }

// Close 关闭数据库。
func Close() error {
	dbLock.Lock()
	defer dbLock.Unlock()
	if db == nil {
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	db = nil
	return sqlDB.Close()
}

// Now 返回当前 Unix 秒。
func Now() int64 { return time.Now().Unix() }

// upsert 按指定冲突列做 INSERT ... ON CONFLICT DO UPDATE。
func upsert(value any, conflictCols ...string) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	if db == nil {
		return fmt.Errorf("数据库未初始化")
	}
	cols := make([]clause.Column, 0, len(conflictCols))
	for _, c := range conflictCols {
		cols = append(cols, clause.Column{Name: c})
	}
	return db.Clauses(clause.OnConflict{Columns: cols, UpdateAll: true}).Create(value).Error
}

// ---------------------------------------------------------------------------
// 写入
// ---------------------------------------------------------------------------

// SaveOwner 保存站点信息。
func SaveOwner(o *Owner) error { return upsert(o, "code") }

// SaveMemberCourses 全量替换某站点的会员等级。
func SaveMemberCourses(ownerCode string, courses []MemberCourse) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	if err := db.Where("owner_code = ?", ownerCode).Delete(&MemberCourse{}).Error; err != nil {
		return err
	}
	if len(courses) == 0 {
		return nil
	}
	now := Now()
	for i := range courses {
		courses[i].OwnerCode = ownerCode
		courses[i].SyncedAt = now
	}
	return db.Create(&courses).Error
}

// SaveArticles 批量保存記事。
func SaveArticles(articles []Article) error {
	if len(articles) == 0 {
		return nil
	}
	return upsert(&articles, "id")
}

// SaveChatRoom 保存聊天室。
func SaveChatRoom(r *ChatRoom) error { return upsert(r, "id") }

// SaveChats 批量保存消息与消息内容。
func SaveChats(chats []Chat, contents []ChatContent) error {
	if len(chats) > 0 {
		if err := upsert(&chats, "id"); err != nil {
			return err
		}
	}
	if len(contents) > 0 {
		if err := upsert(&contents, "id"); err != nil {
			return err
		}
	}
	return nil
}

// SaveMedia 保存媒体记录（按 url_key + sub_dir 去重）。
func SaveMedia(m *Media) error { return upsert(m, "url_key", "sub_dir") }

// SetState 写入同步状态键值。
func SetState(key, value string) error {
	return upsert(&SyncState{Key: key, Value: value, UpdatedAt: Now()}, "key")
}

// GetState 读取同步状态；键不存在时 ok 为 false。
func GetState(key string) (value string, ok bool, err error) {
	var out SyncState
	if err := db.Where("key = ?", key).First(&out).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return out.Value, true, nil
}

// ---------------------------------------------------------------------------
// 查询
// ---------------------------------------------------------------------------

// AllOwners 返回全部站点（按名称排序）。
func AllOwners() ([]Owner, error) {
	var out []Owner
	err := db.Order("name asc").Find(&out).Error
	return out, err
}

// ListMemberCourses 返回某站点我已加入的会员等级（付费在前）。
func ListMemberCourses(ownerCode string) ([]MemberCourse, error) {
	var out []MemberCourse
	err := db.Where("owner_code = ?", ownerCode).Order("is_free asc, tier asc").Find(&out).Error
	return out, err
}

// ListArticles 返回某站点的全部記事（按发布时间从旧到新，用于顺序编号）。
func ListArticles(ownerCode string) ([]Article, error) {
	var out []Article
	err := db.Where("owner_code = ?", ownerCode).Order("published_unix asc, id asc").Find(&out).Error
	return out, err
}

// LocalArticles 返回给定 id 中本地已存在記事的关键状态。
// 既用于统计新增 / 新解锁，也用于会员降级时保留已抓到的正文。
func LocalArticles(ids []int64) (map[int64]LocalArticle, error) {
	out := map[int64]LocalArticle{}
	if len(ids) == 0 {
		return out, nil
	}
	var found []Article
	err := db.Select("id", "authorized", "body", "sanitized_body").
		Where("id IN ?", ids).Find(&found).Error
	if err != nil {
		return out, err
	}
	for _, a := range found {
		out[a.ID] = LocalArticle{
			Authorized:    a.Authorized,
			Body:          a.Body,
			SanitizedBody: a.SanitizedBody,
		}
	}
	return out, nil
}

// ListRooms 返回某站点的聊天室。
func ListRooms(ownerCode string) ([]ChatRoom, error) {
	var out []ChatRoom
	q := db.Order("id asc")
	if ownerCode != "" {
		q = q.Where("owner_code = ?", ownerCode)
	}
	err := q.Find(&out).Error
	return out, err
}

// GetRoom 按 id 取聊天室。
func GetRoom(roomID int64) (*ChatRoom, error) {
	var out ChatRoom
	if err := db.Where("id = ?", roomID).First(&out).Error; err != nil {
		return nil, err
	}
	return &out, nil
}

// ContentIDRange 返回某聊天室本地已同步的 content id 范围。
func ContentIDRange(roomID int64) (minID, maxID int64, err error) {
	var row struct {
		MinID int64
		MaxID int64
	}
	err = db.Model(&ChatContent{}).
		Select("COALESCE(MIN(id),0) as min_id, COALESCE(MAX(id),0) as max_id").
		Where("room_id = ?", roomID).
		Scan(&row).Error
	return row.MinID, row.MaxID, err
}

// ListChats 返回某聊天室的全部消息（按时间升序）。
func ListChats(roomID int64) ([]Chat, error) {
	var out []Chat
	err := db.Where("room_id = ?", roomID).Order("created_unix asc, id asc").Find(&out).Error
	return out, err
}

// ListContents 返回某聊天室的全部消息内容（按 id 升序）。
func ListContents(roomID int64) ([]ChatContent, error) {
	var out []ChatContent
	err := db.Where("room_id = ?", roomID).Order("id asc").Find(&out).Error
	return out, err
}

// FindMedia 按 url_key + sub_dir 查媒体记录。
func FindMedia(urlKey, subDir string) (*Media, error) {
	var out Media
	err := db.Where("url_key = ? AND sub_dir = ?", urlKey, subDir).First(&out).Error
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// MediaBySource 按来源对象取媒体记录（如某篇記事的全部配图）。
func MediaBySource(source string, sourceID int64) ([]Media, error) {
	var out []Media
	err := db.Where("source = ? AND source_id = ?", source, sourceID).Find(&out).Error
	return out, err
}

// MediaByMD5 查内容相同的已下载媒体（用于提示重复）。
func MediaByMD5(md5sum string) ([]Media, error) {
	var out []Media
	err := db.Where("md5 = ?", md5sum).Find(&out).Error
	return out, err
}

// Stats 返回各表条数，用于 status 展示。
func Stats() (map[string]int64, error) {
	out := map[string]int64{}
	tables := []struct {
		name  string
		model any
	}{
		{"owners", &Owner{}},
		{"articles", &Article{}},
		{"chatrooms", &ChatRoom{}},
		{"chats", &Chat{}},
		{"chat_contents", &ChatContent{}},
		{"media", &Media{}},
	}
	for _, t := range tables {
		var n int64
		if err := db.Model(t.model).Count(&n).Error; err != nil {
			return nil, err
		}
		out[t.name] = n
	}
	return out, nil
}
