package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"go.uber.org/zap"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
)

func (s *ScannerService) ingestCloudFile(ctx context.Context, lib *model.Library, rootID, typ, ref, path, name string, size int64, sha1 string, localMeta *LocalMetadata, existingMedia map[string]existingCloudMedia, writeBatch *localMediaWriteBatch, res *ScanResult, forceSeasonNumber int, explicitIdentity *PipelineIngestMediaIdentity) {
	res.Visited++
	ext := strings.ToLower(filepath.Ext(name))
	// A .strm hash identifies the pointer file, not its target video.
	if ext == ".strm" {
		sha1 = ""
	}
	preserveSourceTitle := libraryPreservesSourceTitle(lib)
	title := sourceFilenameTitle(name)
	year, parsedSeason, parsedEpisode := 0, 0, 0
	episodeIdentityTrusted := explicitIdentity != nil
	if !preserveSourceTitle {
		title, year = CleanQueryWithRecognition(ctx, s.repo, name)
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(name), ext)
		}
		parsedSeason, parsedEpisode, episodeIdentityTrusted = scannedMediaEpisodeIdentity(lib, path)
		if explicitIdentity != nil {
			parsedSeason = explicitIdentity.SeasonNum
			parsedEpisode = explicitIdentity.EpisodeNum
			episodeIdentityTrusted = true
		} else if forceSeasonNumber > 0 && parsedEpisode > 0 {
			parsedSeason = forceSeasonNumber
		}
		if librarySupportsSeasons(lib) || parsedSeason > 0 || parsedEpisode > 0 {
			if seriesTitle, seriesYear := cloudSeriesTitleFromMediaPath(path); seriesTitle != "" {
				title = seriesTitle
				if seriesYear > 0 {
					year = seriesYear
				}
			}
		}
	}
	if title == "" {
		title = ref
	}
	expectedSTRMURL := BuildRelativeCloudPlayURL(typ, ref)
	m := &model.Media{
		LibraryID:     lib.ID,
		LibraryRootID: strings.TrimSpace(rootID),
		Title:         title,
		Year:          year,
		Path:          path,
		SizeBytes:     size,
		UpstreamSHA1:  sha1,
		Container:     strings.TrimPrefix(ext, "."),
		STRMURL:       expectedSTRMURL,
		ScrapeStatus:  "pending",
		SeasonNum:     parsedSeason,
		EpisodeNum:    parsedEpisode,
	}
	if ext == ".strm" {
		if targetURL, err := s.resolveCloudSTRMTarget(ctx, typ, ref); err == nil && targetURL != "" {
			m.STRMURL = targetURL
		} else if err != nil {
			s.log.Debug("read cloud strm failed", zap.String("ref", ref), zap.Error(err))
		}
	}
	if localMeta != nil {
		applyLocalMetadata(m, localMeta)
		if localMeta.MediaInfo != nil {
			if localMeta.MediaInfo.Size == size && size > 0 {
				applyLocalTechnicalMetadata(m, localMeta.MediaInfo.Technical.LocalTechnicalMetadata)
				if localMeta.MediaInfo.Technical.Container != "" {
					m.Container = localMeta.MediaInfo.Technical.Container
				}
				m.BitRate = localMeta.MediaInfo.Technical.BitRate
			} else {
				addScanError(res, path, errors.New("媒体信息附属 JSON 大小不匹配，技术字段未导入"))
			}
		}
		s.queueCloudArtworkPrefetch(localMeta.PosterURL)
		s.queueCloudArtworkPrefetch(localMeta.BackdropURL)
	}
	if preserveSourceTitle {
		preserveSourceTitleIdentity(m, name)
	}
	if explicitIdentity != nil {
		m.SeasonNum = explicitIdentity.SeasonNum
		m.EpisodeNum = explicitIdentity.EpisodeNum
	}
	if !librarySupportsSeasons(lib) && !episodeIdentityTrusted {
		clearUntrustedEpisodeMetadata(m)
	}
	if LibraryIsAdult(*lib) {
		m.NSFW = true
	}
	if _, hints := pathHintMetadata(path, librarySupportsSeasons(lib) || episodeIdentityTrusted); hints.useful() {
		if hints.TMDbID > 0 && m.TMDbID <= 0 {
			m.TMDbID = hints.TMDbID
		}
		if hints.BangumiID > 0 && m.BangumiID <= 0 {
			m.BangumiID = hints.BangumiID
		}
		if strings.TrimSpace(hints.DoubanID) != "" && strings.TrimSpace(m.DoubanID) == "" {
			m.DoubanID = strings.TrimSpace(hints.DoubanID)
		}
		if strings.TrimSpace(hints.TheTVDBID) != "" && strings.TrimSpace(m.TheTVDBID) == "" {
			m.TheTVDBID = strings.TrimSpace(hints.TheTVDBID)
		}
	}
	isNewMedia := false
	if existingMedia != nil {
		existing, exists := existingMedia[path]
		isNewMedia = !exists
		sameIdentity := exists && existing.SizeBytes == size && (sha1 == "" || existing.UpstreamSHA1 == "" || existing.UpstreamSHA1 == sha1)
		if sameIdentity {
			preserveCloudTrackMetadata(m, existing)
		}
		if sameIdentity && (sha1 == "" || existing.UpstreamSHA1 == sha1) && existing.LibraryID == lib.ID && existing.STRMURL == expectedSTRMURL && !cloudMetadataNeedsRefresh(existing, localMeta) && !cloudDerivedMetadataNeedsRefresh(existing, m) {
			res.Skipped++
			return
		}
	} else {
		isNewMedia = !s.mediaPathExists(ctx, path)
	}
	if localMeta != nil {
		res.LocalMetadata++
	}
	if isNewMedia && writeBatch != nil {
		writeBatch.Add(path, m)
		return
	}
	if err := s.repo.Media.Upsert(ctx, m); err != nil {
		if errors.Is(err, repository.ErrMediaHiddenByUser) {
			res.Skipped++
			return
		}
		addScanError(res, path, err)
		s.log.Warn("upsert cloud media failed", zap.String("path", path), zap.Error(err))
		return
	}
	if isNewMedia {
		res.Added++
	} else {
		res.Updated++
	}
	if s.hub != nil && (res.Visited == 1 || res.Visited%100 == 0) {
		s.hub.Publish("scan", map[string]any{
			"library_id": lib.ID,
			"path":       path,
			"visited":    res.Visited,
			"added":      res.Added,
			"updated":    res.Updated,
			"cloud":      true,
		})
	}
}

func preserveCloudTrackMetadata(media *model.Media, existing existingCloudMedia) {
	preserveScannedTrackMetadata(media, trackMetadataFromCloud(existing))
}
