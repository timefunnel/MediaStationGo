package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
)

const MaxMediaCodePresenceBatch = 100

var ErrInvalidMediaCodePresence = errors.New("invalid media code presence request")

var ltxSourceLabelPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])ltx(?:[^a-z0-9]|$)`)

type MediaCodePresence struct {
	Code       string   `json:"code"`
	Present    bool     `json:"present"`
	SizesBytes []int64  `json:"sizes_bytes"`
	SourceTags []string `json:"source_tags"`
}

// FindVisibleCodePresence summarizes all active source versions in the selected
// library. Neither storage paths nor file identities are exposed to clients.
func (s *MediaService) FindVisibleCodePresence(ctx context.Context, libraryID string, codes []string, visibility MediaVisibility) ([]MediaCodePresence, error) {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" || len(codes) == 0 || len(codes) > MaxMediaCodePresenceBatch {
		return nil, fmt.Errorf("%w: library_id and 1 to 100 codes are required", ErrInvalidMediaCodePresence)
	}
	requested := make([]string, 0, len(codes))
	normalized := make(map[string]string, len(codes))
	for _, value := range codes {
		code := strings.ToUpper(strings.TrimSpace(value))
		identity := normalizeAdultCode(code)
		if len([]rune(code)) > 100 || identity == "" {
			return nil, fmt.Errorf("%w: unsupported code", ErrInvalidMediaCodePresence)
		}
		if _, exists := normalized[code]; exists {
			continue
		}
		requested = append(requested, code)
		normalized[code] = identity
	}

	library, err := s.repo.Library.FindByID(ctx, libraryID)
	if err != nil {
		return nil, err
	}
	if library == nil || !LibraryVisibleForUser(ctx, s.repo, *library, visibility) {
		return nil, ErrMediaNotFound
	}
	filter := repository.MediaQueryFilter{
		IncludeNSFW: visibility.IncludeNSFW, AllowedLibraryIDs: visibility.AllowedLibraryIDs,
		HiddenLibraryIDs: visibility.HiddenLibraryIDs,
	}
	// Reuse the existing media revision and visibility-scoped key. A scan,
	// delete or metadata edit invalidates this summary with the other media caches.
	cacheKey := fmt.Sprintf("media:code-presence:v1:%d:%s",
		s.mediaCacheRevision(ctx), s.mediaListCacheKey(libraryID, []string{libraryID}, 0, 0, filter))
	index := map[string]MediaCodePresence{}
	if s.cache == nil || !s.cache.GetJSON(ctx, cacheKey, &index) {
		rows, err := s.repo.Media.ListCodePresenceCandidates(ctx, libraryID, filter)
		if err != nil {
			return nil, err
		}
		index = summarizeMediaCodes(rows)
		if s.cache != nil {
			s.cache.SetJSON(ctx, cacheKey, index, 15*time.Second)
		}
	}

	result := make([]MediaCodePresence, 0, len(requested))
	for _, code := range requested {
		item, found := index[normalized[code]]
		if !found {
			item = MediaCodePresence{SizesBytes: []int64{}, SourceTags: []string{}}
		}
		item.Code = code
		result = append(result, item)
	}
	return result, nil
}

func summarizeMediaCodes(rows []model.Media) map[string]MediaCodePresence {
	index := make(map[string]MediaCodePresence)
	for _, media := range rows {
		code := firstNonEmpty(normalizeAdultCode(media.OriginalName),
			AdultCodeFromMediaPath(media.Path), normalizeAdultCode(media.Title))
		if code == "" {
			continue
		}
		item, exists := index[code]
		if !exists {
			item = MediaCodePresence{Code: code, Present: true, SizesBytes: []int64{}, SourceTags: []string{}}
		}
		if media.SizeBytes > 0 && !slices.Contains(item.SizesBytes, media.SizeBytes) {
			item.SizesBytes = append(item.SizesBytes, media.SizeBytes)
		}
		if !slices.Contains(item.SourceTags, "LTX") && mediaHasLTXSourceLabel(media) {
			item.SourceTags = append(item.SourceTags, "LTX")
		}
		index[code] = item
	}
	for code, item := range index {
		slices.Sort(item.SizesBytes)
		index[code] = item
	}
	return index
}

func mediaHasLTXSourceLabel(media model.Media) bool {
	for _, value := range []string{media.OriginalName, media.Path} {
		name := value
		if decoded, err := url.PathUnescape(name); err == nil {
			name = decoded
		}
		// Literal percent characters are valid in unescaped source filenames.
		if ltxSourceLabelPattern.MatchString(filepath.Base(strings.ReplaceAll(name, "\\", "/"))) {
			return true
		}
	}
	return false
}
