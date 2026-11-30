package repository

import (
	"context"

	"github.com/ShukeBta/MediaStationGo/internal/model"
)

// ListCodePresenceCandidates reads only the fields needed to summarize a
// library's source versions. Work grouping and full-text search are unnecessary.
func (r *MediaRepository) ListCodePresenceCandidates(ctx context.Context, libraryID string, filter MediaQueryFilter) ([]model.Media, error) {
	items := []model.Media{}
	query := r.db.WithContext(ctx).Model(&model.Media{}).
		Select("title", "original_name", "path", "size_bytes").
		Where("library_id = ?", libraryID)
	if err := applyMediaQueryFilter(query, filter).Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}
