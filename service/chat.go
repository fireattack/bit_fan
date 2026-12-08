package service

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// chatPersistResult 是一次落库的结果。
type chatPersistResult struct {
	NewContents int
	MinID       int64
	MaxID       int64
	MinChatID   int64
}

// syncRoomChats 同步一个聊天室的全部消息。
//
// 分页语义（实测）：
//   - 不带游标 → 最新一页；
//   - 向前（更新）：exclude=true, max_index=N, since_index=0，游标 = 上一页最大 content id；
//   - 向后（更旧）：exclude=true, max_index=0, since_index=N，游标 = 上一页最小 content id；
//   - 游标必须是 chat_contents[].id，用 chat id 会跳过大段历史。
func (s *Syncer) syncRoomChats(owner *dal.Owner, room *dal.ChatRoom) (int, error) {
	pageSize := config.Sync.ChatPageSize
	maxPages := config.Sync.MaxChatPages
	delay := time.Duration(config.Sync.PageDelayMS) * time.Millisecond

	slug := owner.StockCode
	if slug == "" {
		return 0, fmt.Errorf("站点 %s 缺少 stock.code，无法拉取聊天", owner.Name)
	}

	totalNew := 0
	pages := 0

	// 本地已有范围（必须在本次拉取之前取，否则会被首屏数据污染判断）
	preMin, preMax, err := dal.ContentIDRange(room.ID)
	if err != nil {
		return 0, err
	}

	fetch := func(q bitfan.ChatsQuery) ([]bitfan.Chat, *bitfan.ChatMeta, error) {
		if delay > 0 && pages > 0 {
			time.Sleep(delay)
		}
		pages++
		chats, meta, err := s.Client.Chats(slug, q)
		if err != nil {
			return nil, nil, err
		}
		return chats, meta, nil
	}

	// 1) 最新一页（不带游标）
	tailChats, tailMeta, err := fetch(bitfan.ChatsQuery{RoomID: room.ID})
	if err != nil {
		return 0, err
	}
	if len(tailChats) > 0 {
		res, err := s.persistChats(owner, room, tailChats)
		if err != nil {
			return totalNew, err
		}
		totalNew += res.NewContents
	}

	minID, maxID, err := dal.ContentIDRange(room.ID)
	if err != nil {
		return totalNew, err
	}

	// 2) 向前补齐新消息（本地已有记录时）
	if preMax > 0 {
		cursor := preMax
		for pages < maxPages {
			chats, _, err := fetch(bitfan.ChatsQuery{
				RoomID: room.ID, Cursor: cursor, Exclude: true,
				MaxIndex: pageSize, SinceIndex: 0,
			})
			if err != nil {
				return totalNew, err
			}
			if len(chats) == 0 {
				break
			}
			res, err := s.persistChats(owner, room, chats)
			if err != nil {
				return totalNew, err
			}
			totalNew += res.NewContents
			if res.MaxID <= cursor {
				break // 没有推进，避免死循环
			}
			cursor = res.MaxID
			if len(chats) < pageSize {
				break
			}
		}
	}

	// 3) 向后回溯历史（首次同步，或显式要求全量）
	if preMin == 0 {
		cursor := minID
		if cursor == 0 && len(tailChats) > 0 {
			cursor = contentMinID(tailChats)
		}
		oldestChatID := int64(0)
		if tailMeta != nil {
			oldestChatID = tailMeta.OldestID
		}
		for pages < maxPages && cursor > 0 {
			chats, meta, err := fetch(bitfan.ChatsQuery{
				RoomID: room.ID, Cursor: cursor, Exclude: true,
				MaxIndex: 0, SinceIndex: pageSize,
			})
			if err != nil {
				return totalNew, err
			}
			if len(chats) == 0 {
				break
			}
			res, err := s.persistChats(owner, room, chats)
			if err != nil {
				return totalNew, err
			}
			totalNew += res.NewContents
			if meta != nil && meta.OldestID > 0 {
				oldestChatID = meta.OldestID
			}
			if res.MinID >= cursor {
				break
			}
			cursor = res.MinID
			// 已经翻到房间最老的一条
			if oldestChatID > 0 && res.MinChatID <= oldestChatID {
				break
			}
		}
	}

	// 更新本地同步范围
	minID, maxID, err = dal.ContentIDRange(room.ID)
	if err != nil {
		return totalNew, err
	}
	room.MinContentID = minID
	room.MaxContentID = maxID
	room.SyncedAt = dal.Now()
	if err := dal.SaveChatRoom(room); err != nil {
		return totalNew, err
	}
	return totalNew, nil
}

// persistChats 把一批消息写入数据库并下载其中的图片。
func (s *Syncer) persistChats(owner *dal.Owner, room *dal.ChatRoom, chats []bitfan.Chat) (chatPersistResult, error) {
	var res chatPersistResult
	if len(chats) == 0 {
		return res, nil
	}

	rows := make([]dal.Chat, 0, len(chats))
	contents := make([]dal.ChatContent, 0, len(chats))
	ids := make([]int64, 0, len(chats))

	for _, ch := range chats {
		createdUnix := int64(0)
		if t, err := utils.ParseTime(ch.CreatedAt); err == nil {
			createdUnix = t.Unix()
		}
		rows = append(rows, dal.Chat{
			ID: ch.ID, RoomID: room.ID, OwnerCode: owner.Code,
			UserID: ch.User.ID, Nickname: ch.User.Nickname, ProfileImage: ch.User.ProfileImage,
			Type: ch.Type, OwnerFlag: ch.OwnerFlag, OwnFlag: ch.OwnFlag,
			CreatedAt: ch.CreatedAt, CreatedUnix: createdUnix,
			RawJSON: string(ch.Raw),
		})
		if res.MinChatID == 0 || ch.ID < res.MinChatID {
			res.MinChatID = ch.ID
		}

		for _, cc := range ch.ChatContents {
			ccUnix := int64(0)
			if t, err := utils.ParseTime(cc.CreatedAt); err == nil {
				ccUnix = t.Unix()
			}
			contents = append(contents, dal.ChatContent{
				ID: cc.ID, ChatID: ch.ID, RoomID: room.ID, OwnerCode: owner.Code,
				Type: cc.Type, Status: cc.Status, Body: cc.Body, Language: cc.Language,
				ImageURL: cc.ImageURL, ThumbnailURL: cc.ThumbnailURL,
				ImageWidth: cc.ImageWidth, ImageHeight: cc.ImageHeight,
				CreatedAt: cc.CreatedAt, CreatedUnix: ccUnix,
				ReactionJSON: string(cc.Reaction), ReplyID: replyID(cc.Reply),
				OwnerFlag: ch.OwnerFlag, RawJSON: string(cc.Raw),
			})
			ids = append(ids, cc.ID)
			if res.MinID == 0 || cc.ID < res.MinID {
				res.MinID = cc.ID
			}
			if cc.ID > res.MaxID {
				res.MaxID = cc.ID
			}
		}
	}

	// 统计哪些是新的
	existing := map[int64]bool{}
	if len(ids) > 0 {
		var found []dal.ChatContent
		if err := dal.DB().Where("id IN ?", ids).Find(&found).Error; err == nil {
			for _, f := range found {
				existing[f.ID] = true
			}
		}
	}
	for _, id := range ids {
		if !existing[id] {
			res.NewContents++
		}
	}
	if err := dal.SaveChats(rows, contents); err != nil {
		return res, err
	}

	// 下载图片
	if s.Downloader != nil {
		for _, ch := range chats {
			for _, cc := range ch.ChatContents {
				if cc.ImageURL == "" {
					continue
				}
				t, err := utils.ParseTime(cc.CreatedAt)
				if err != nil {
					t = utils.ParseTimeOr(ch.CreatedAt, time.Now())
				}
				req := MediaRequest{
					OwnerCode: owner.Code, OwnerDir: owner.DirName,
					Source: "chat", SourceID: cc.ID, Kind: "image",
					URL: cc.ImageURL, Time: t,
					SubDir:       s.chatImagesSubDir(owner, room),
					OwnerCopy:    ch.OwnerFlag,
					OwnerCopyDir: config.Sync.OwnerImageDir,
				}
				if _, err := s.Downloader.Save(req); err != nil {
					s.logf("  [warn] 下载聊天图片失败 (content %d): %v", cc.ID, err)
				}
			}
		}
	}
	return res, nil
}

func contentMinID(chats []bitfan.Chat) int64 {
	var min int64
	for _, ch := range chats {
		for _, cc := range ch.ChatContents {
			if min == 0 || cc.ID < min {
				min = cc.ID
			}
		}
	}
	return min
}

func replyID(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var r struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0
	}
	return r.ID
}

// chatImagesSubDir 返回聊天图片的存放子目录（相对 fc 目录）。
func (s *Syncer) chatImagesSubDir(owner *dal.Owner, room *dal.ChatRoom) string {
	if config.Sync.ChatImagesScope == "room" {
		return filepath.ToSlash(filepath.Join("chatrooms", room.DirName, "images"))
	}
	return "chat_images"
}

// roomSubDir 返回聊天室记录目录（相对 fc 目录）。
func (s *Syncer) roomSubDir(room *dal.ChatRoom) string {
	return filepath.ToSlash(filepath.Join("chatrooms", room.DirName))
}

// backfillOwnerImages 扫描本地记录，补齐 fc 主（owner_flag=true）图片的额外副本。
//
// 增量同步不会重复遇到旧消息，所以单独做一次回填，保证 owner_images 始终完整。
func (s *Syncer) backfillOwnerImages(owner *dal.Owner, room *dal.ChatRoom) {
	if s.Downloader == nil {
		return
	}
	var contents []dal.ChatContent
	if err := dal.DB().
		Where("room_id = ? AND owner_flag = ? AND image_url <> ''", room.ID, true).
		Order("id asc").
		Find(&contents).Error; err != nil {
		s.logf("    [warn] 读取 fc 主图片记录失败: %v", err)
		return
	}
	if len(contents) == 0 {
		return
	}
	subDir := s.chatImagesSubDir(owner, room)
	for _, cc := range contents {
		req := MediaRequest{
			OwnerCode: owner.Code, OwnerDir: owner.DirName,
			Source: "chat", SourceID: cc.ID, Kind: "image",
			URL: cc.ImageURL, Time: utils.ParseTimeOr(cc.CreatedAt, time.Now()),
			SubDir: subDir, OwnerCopy: true,
			OwnerCopyDir: config.Sync.OwnerImageDir,
		}
		if _, err := s.Downloader.Save(req); err != nil {
			s.logf("    [warn] 补齐 fc 主图片失败 (content %d): %v", cc.ID, err)
		}
	}
}
