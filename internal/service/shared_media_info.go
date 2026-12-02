package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
	"github.com/ShukeBta/MediaStationGo/internal/service/cloud"
)

const sharedMediaInfoEndpoint = "https://115server.ddsrem.com/emby_mediainfo_data/get"
const sharedMediaInfoMissingSQL = `(duration_sec <= 0 OR width <= 0 OR height <= 0 OR COALESCE(video_codec, '') = '' OR COALESCE(audio_codec, '') = '' OR frame_rate <= 0 OR audio_channels <= 0 OR video_bit_depth <= 0 OR bit_rate <= 0 OR video_bit_rate <= 0 OR audio_bit_rate <= 0 OR audio_sample_rate <= 0 OR COALESCE(container, '') = '' OR COALESCE(video_profile, '') = '' OR COALESCE(video_range, '') = '' OR COALESCE(audio_channel_layout, '') = '')`

// No storage resolver or prober is available here. A lookup can only read the
// local DB and send whole-file SHA-1 values to the shared metadata service.
type SharedMediaInfoService struct {
	repo             *repository.Container
	client           *http.Client
	mu               sync.Mutex
	lastRequest      time.Time
	cacheInvalidator func(context.Context)
}

func NewSharedMediaInfoService(repo *repository.Container) *SharedMediaInfoService {
	return &SharedMediaInfoService{repo: repo, client: &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type SharedMediaInfoItem struct {
	MediaID string `json:"media_id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Source  string `json:"source,omitempty"`
	Updated bool   `json:"updated"`
	Error   string `json:"error,omitempty"`
}

type SharedMediaInfoReport struct {
	Selected  int                   `json:"selected"`
	Requests  int                   `json:"requests"`
	Hashes    int                   `json:"hashes"`
	CacheHits int                   `json:"cache_hits"`
	Updated   int                   `json:"updated"`
	Items     []SharedMediaInfoItem `json:"items"`
}

type SharedMediaInfoSnapshot struct {
	Eligible    int64                         `json:"eligible"`
	MissingHash int64                         `json:"missing_hash"`
	Counts      map[string]int64              `json:"counts"`
	Recent      []model.SharedMediaInfoLookup `json:"recent"`
}

func (s *SharedMediaInfoService) eligible(ctx context.Context, libraryID string) *gorm.DB {
	query := s.repo.DB.WithContext(ctx).Model(&model.Media{}).Where("path LIKE ? AND size_bytes > 0 AND LOWER(path) NOT LIKE ?", "cloud://openlist/%", "%.strm").Where(sharedMediaInfoMissingSQL)
	if libraryID != "" {
		query = query.Where("library_id = ?", libraryID)
	}
	return query
}

func (s *SharedMediaInfoService) pending(ctx context.Context, libraryID string) *gorm.DB {
	return s.eligible(ctx, libraryID).Where("COALESCE(upstream_sha1, '') <> ''").Where(`shared_media_info_checked_at IS NULL OR shared_media_info_checked_at < ? OR (shared_media_info_status = 'error' AND shared_media_info_checked_at < ?)`, time.Now().Add(-7*24*time.Hour), time.Now().Add(-time.Hour))
}

func (s *SharedMediaInfoService) Snapshot(ctx context.Context, libraryID string) (*SharedMediaInfoSnapshot, error) {
	out := &SharedMediaInfoSnapshot{Counts: map[string]int64{}, Recent: []model.SharedMediaInfoLookup{}}
	if err := s.pending(ctx, libraryID).Count(&out.Eligible).Error; err != nil {
		return nil, err
	}
	if err := s.eligible(ctx, libraryID).Where("COALESCE(upstream_sha1, '') = ''").Count(&out.MissingHash).Error; err != nil {
		return nil, err
	}
	var counts []struct {
		Status string
		Total  int64
	}
	if err := s.repo.DB.WithContext(ctx).Model(&model.SharedMediaInfoLookup{}).Select("status, COUNT(*) AS total").Group("status").Scan(&counts).Error; err != nil {
		return nil, err
	}
	for _, count := range counts {
		out.Counts[count.Status] = count.Total
	}
	if err := s.repo.DB.WithContext(ctx).Order("checked_at DESC, sha1").Limit(20).Find(&out.Recent).Error; err != nil {
		return nil, err
	}
	return out, nil
}

type mediaInfoIdentity struct {
	sha1 string
	size int64
}

func (s *SharedMediaInfoService) Fill(ctx context.Context, libraryID string, limit int) (*SharedMediaInfoReport, error) {
	out := &SharedMediaInfoReport{Items: []SharedMediaInfoItem{}}
	defer func() {
		if out.Updated > 0 && s.cacheInvalidator != nil {
			s.cacheInvalidator(context.WithoutCancel(ctx))
		}
	}()
	if limit < 1 || limit > 200 {
		return out, errors.New("每轮媒体数必须在 1～200 之间")
	}
	if !s.mu.TryLock() {
		return out, errors.New("已有共享媒体信息补齐正在执行")
	}
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var targets []model.Media
	if err := s.pending(ctx, libraryID).Order("updated_at, id").Limit(limit).Find(&targets).Error; err != nil {
		return out, err
	}
	out.Selected = len(targets)
	lookups := map[mediaInfoIdentity]model.SharedMediaInfoLookup{}
	techs := map[mediaInfoIdentity]mediaInfoTechnical{}
	sharedTechs := map[mediaInfoIdentity]mediaInfoTechnical{}
	missing := []string{}
	requested := map[string]bool{}
	for i := range targets {
		m := &targets[i]
		normalized, err := cloud.NormalizeSHA1(m.UpstreamSHA1)
		if err != nil || normalized == "" || normalized != m.UpstreamSHA1 {
			return out, errors.New("数据库中的上游 SHA-1 无效，请检查扫描数据")
		}
		key := mediaInfoIdentity{m.UpstreamSHA1, m.SizeBytes}
		if _, exists := lookups[key]; exists {
			continue
		}
		// Reuse local same-file metadata first, preferring a completed probe.
		var donors []model.Media
		if err := s.repo.DB.WithContext(ctx).Where("upstream_sha1 = ? AND size_bytes = ?", key.sha1, key.size).
			Order("media_probe_version DESC, updated_at DESC, id").Limit(200).Find(&donors).Error; err != nil {
			return out, err
		}
		merged := model.Media{}
		for _, donor := range donors {
			fillMediaInfo(&merged, technicalFromMedia(donor))
		}
		techs[key] = technicalFromMedia(merged)
		if !sharedMediaInfoMissing(&merged) {
			lookups[key] = model.SharedMediaInfoLookup{Status: "local"}
			continue
		}
		var cached model.SharedMediaInfoLookup
		err = s.repo.DB.WithContext(ctx).First(&cached, "sha1 = ? AND size_bytes = ?", key.sha1, key.size).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return out, err
		}
		if err == nil && (cached.Status == "hit" || (cached.Status != "error" && time.Since(cached.CheckedAt) < 7*24*time.Hour) || (cached.Status == "error" && time.Since(cached.CheckedAt) < time.Hour)) {
			if cached.Status == "hit" {
				var technical mediaInfoTechnical
				if err := json.Unmarshal([]byte(cached.TechnicalJSON), &technical); err != nil {
					return out, fmt.Errorf("共享媒体信息缓存损坏: %w", err)
				}
				sharedTechs[key] = technical
			}
			lookups[key] = cached
			out.CacheHits++
			continue
		}
		lookups[key] = model.SharedMediaInfoLookup{SHA1: key.sha1, SizeBytes: key.size}
		if !requested[key.sha1] {
			requested[key.sha1] = true
			missing = append(missing, key.sha1)
		}
	}
	var queryErr error
	// A bounded persistence context lets request errors be recorded after a
	// canceled read, without extending the write budget once per media row.
	var saveCtx context.Context
	var saveCancel context.CancelFunc
	if len(missing) > 0 {
		if time.Since(s.lastRequest) < 5*time.Second {
			return out, errors.New("共享服务请求间隔至少 5 秒，请稍后执行下一轮")
		}
		out.Requests, out.Hashes = 1, len(missing)
		var records map[string]*string
		records, queryErr = s.fetch(ctx, missing)
		s.lastRequest = time.Now()
		saveCtx, saveCancel = context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer saveCancel()
		for key, lookup := range lookups {
			if lookup.Status != "" {
				continue
			}
			lookup.CheckedAt = time.Now()
			if queryErr != nil {
				lookup.Status, lookup.Error = "error", queryErr.Error()
			} else if records[key.sha1] == nil {
				lookup.Status = "miss"
			} else {
				technical, err := decodeSharedMediaInfo(*records[key.sha1], key.size)
				if err != nil {
					lookup.Status, lookup.Error = "invalid", err.Error()
				} else {
					lookup.Status = "hit"
					body, err := json.Marshal(technical)
					if err != nil {
						return out, err
					}
					lookup.TechnicalJSON = string(body)
					sharedTechs[key] = technical
				}
			}
			// Request failures stay errors even when cancellation caused them.
			err := s.repo.DB.WithContext(saveCtx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&lookup).Error
			if err != nil {
				return out, fmt.Errorf("保存共享媒体信息查询结果失败: %w", err)
			}
			lookups[key] = lookup
		}
	}
	if saveCtx == nil {
		saveCtx, saveCancel = context.WithTimeout(ctx, 15*time.Second)
		defer saveCancel()
	}
	for _, target := range targets {
		key := mediaInfoIdentity{target.UpstreamSHA1, target.SizeBytes}
		lookup := lookups[key]
		item := SharedMediaInfoItem{MediaID: target.ID, Title: target.Title, Status: lookup.Status, Error: lookup.Error}
		// Lock and reread before filling so a concurrent probe or rescan wins.
		err := s.repo.DB.WithContext(saveCtx).Transaction(func(tx *gorm.DB) error {
			var current model.Media
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, "id = ?", target.ID).Error; err != nil {
				return err
			}
			if current.UpstreamSHA1 != key.sha1 || current.SizeBytes != key.size {
				item.Status = "changed"
				return nil
			}
			localChanged := fillMediaInfo(&current, techs[key])
			sharedChanged := fillMediaInfo(&current, sharedTechs[key])
			item.Updated = localChanged || sharedChanged
			updates := mediaInfoUpdates(current)
			updates["shared_media_info_status"], updates["shared_media_info_checked_at"] = lookup.Status, time.Now()
			if item.Updated {
				switch {
				case localChanged && sharedChanged:
					item.Source = "local+p115center"
				case sharedChanged:
					item.Source = "p115center"
				default:
					item.Source = "local"
				}
				updates["shared_media_info_source"] = item.Source
			}
			return tx.Model(&current).Updates(updates).Error
		})
		if err != nil {
			return out, err
		}
		if item.Updated {
			out.Updated++
		}
		out.Items = append(out.Items, item)
	}
	return out, queryErr
}

func sharedMediaInfoMissing(m *model.Media) bool {
	return m.DurationSec <= 0 || m.Width <= 0 || m.Height <= 0 || m.VideoCodec == "" || m.AudioCodec == "" || m.FrameRate <= 0 || m.AudioChannels <= 0 || m.VideoBitDepth <= 0 || m.BitRate <= 0 || m.VideoBitRate <= 0 || m.AudioBitRate <= 0 || m.AudioSampleRate <= 0 || m.Container == "" || m.VideoProfile == "" || m.VideoRange == "" || m.AudioChannelLayout == ""
}

func (s *SharedMediaInfoService) fetch(ctx context.Context, hashes []string) (map[string]*string, error) {
	body, err := json.Marshal(map[string]any{"sha1s": hashes})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sharedMediaInfoEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("共享媒体信息服务请求失败，未转入文件探测: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("共享媒体信息服务返回 HTTP %d", resp.StatusCode)
	}
	response, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("读取共享媒体信息响应失败: %w", err)
	}
	if len(response) > 16<<20 {
		return nil, errors.New("共享媒体信息响应超出大小限制")
	}
	var entries []struct {
		SHA1 string          `json:"sha1"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response, &entries); err != nil {
		return nil, errors.New("共享媒体信息响应 JSON 无效")
	}
	wanted := map[string]bool{}
	for _, hash := range hashes {
		wanted[hash] = true
	}
	out := make(map[string]*string, len(hashes))
	for _, entry := range entries {
		hash, err := cloud.NormalizeSHA1(entry.SHA1)
		if err != nil || !wanted[hash] {
			return nil, errors.New("共享媒体信息响应包含非请求 SHA-1")
		}
		if _, exists := out[hash]; exists {
			return nil, errors.New("共享媒体信息响应包含重复 SHA-1")
		}
		if len(entry.Data) == 0 {
			return nil, errors.New("共享媒体信息响应缺少 data 字段，未记为未命中")
		}
		var data *string
		if err := json.Unmarshal(entry.Data, &data); err != nil {
			return nil, errors.New("共享媒体信息 data 字段必须是字符串或 null")
		}
		out[hash] = data
	}
	if len(out) != len(wanted) {
		return nil, errors.New("共享媒体信息响应缺少请求项，未记为未命中")
	}
	return out, nil
}
