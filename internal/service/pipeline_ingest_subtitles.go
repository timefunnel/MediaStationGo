package service

import (
	"context"
	"errors"
	"strings"

	"go.uber.org/zap"
)

func pendingIngestCloudSubtitles(result PipelineIngestResult, explicitIdentities bool) []CloudSubtitleMaterializeResult {
	mediaIDs := []string{result.Media.ID}
	for _, item := range result.MediaItems {
		if item.MatchMode == "path" && (item.MatchPath != "" || explicitIdentities) {
			mediaIDs = append(mediaIDs, item.ID)
		}
	}
	items := make([]CloudSubtitleMaterializeResult, 0, len(mediaIDs))
	for _, id := range pipelineCompactStrings(mediaIDs) {
		items = append(items, CloudSubtitleMaterializeResult{MediaID: id, Status: "pending"})
	}
	return items
}

func (s *PipelineIngestService) scheduleCloudSubtitleEnhancement(id string) bool {
	if s == nil || s.subtitle == nil || !s.claimCloudSubtitleEnhancement(id) {
		return false
	}
	go s.runCloudSubtitleEnhancement(id)
	return true
}

func (s *PipelineIngestService) claimCloudSubtitleEnhancement(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.enhancing[id] {
		return false
	}
	s.enhancing[id] = true
	return true
}

func (s *PipelineIngestService) releaseCloudSubtitleEnhancement(id string) {
	s.mu.Lock()
	delete(s.enhancing, id)
	s.mu.Unlock()
}

func (s *PipelineIngestService) RetryCloudSubtitleFailures(id, retryKey string) (PipelineIngestJob, error) {
	if s == nil || s.subtitle == nil {
		return PipelineIngestJob{}, errors.New("subtitle service unavailable")
	}
	id = strings.TrimSpace(id)
	retryKey = strings.TrimSpace(retryKey)
	if id == "" || retryKey == "" || len(retryKey) > 128 {
		return PipelineIngestJob{}, errors.New("ingest job ID and valid subtitle retry key are required")
	}
	if !s.claimCloudSubtitleEnhancement(id) {
		return s.Get(id)
	}
	started := false
	defer func() {
		if !started {
			s.releaseCloudSubtitleEnhancement(id)
		}
	}()
	job, err := s.Get(id)
	if err != nil {
		return PipelineIngestJob{}, err
	}
	if job.Status != PipelineIngestStatusCompleted || job.Result.Media == nil || len(job.Result.CloudSubtitleItems) == 0 {
		return PipelineIngestJob{}, errors.New("completed ingest job with per-media subtitle results is required")
	}
	if job.Result.CloudSubtitleRetryKey == retryKey || job.Result.CloudSubtitleStatus != "failed" {
		return job, nil
	}
	if err := s.updateJobResult(id, func(result *PipelineIngestResult) {
		result.CloudSubtitleRetryKey = retryKey
		result.CloudSubtitleStatus = "pending"
		result.CloudSubtitleError = ""
		for i, item := range result.CloudSubtitleItems {
			if item.Status == "failed" {
				result.CloudSubtitleItems[i] = CloudSubtitleMaterializeResult{MediaID: item.MediaID, Status: "pending"}
			}
		}
	}); err != nil {
		return PipelineIngestJob{}, err
	}
	started = true
	go s.runCloudSubtitleEnhancement(id)
	return s.Get(id)
}

func (s *PipelineIngestService) runCloudSubtitleEnhancement(id string) {
	defer s.releaseCloudSubtitleEnhancement(id)
	job, err := s.Get(id)
	if err != nil {
		if s.log != nil {
			s.log.Warn("pipeline cloud subtitle job load failed", zap.String("job_id", id), zap.Error(err))
		}
		return
	}
	if job.Status != PipelineIngestStatusCompleted || job.Result.Media == nil {
		return
	}
	status := strings.TrimSpace(job.Result.CloudSubtitleStatus)
	if status != "pending" && status != "running" {
		return
	}
	items := job.Result.CloudSubtitleItems
	if len(items) == 0 {
		items = pendingIngestCloudSubtitles(job.Result, len(job.Request.TargetMediaIdentities) > 0)
	}
	if err := s.updateJobResult(id, func(result *PipelineIngestResult) {
		result.CloudSubtitleStatus = "running"
		result.CloudSubtitleError = ""
		result.CloudSubtitleItems = items
	}); err != nil {
		if s.log != nil {
			s.log.Warn("pipeline cloud subtitle status update failed", zap.String("job_id", id), zap.Error(err))
		}
		return
	}
	var indexes []int
	var mediaIDs []string
	for i, item := range items {
		if item.Status == "pending" {
			indexes = append(indexes, i)
			mediaIDs = append(mediaIDs, item.MediaID)
		}
	}
	updated, enhanceErr := s.subtitle.ensureCloudSubtitlesForMedia(context.Background(), mediaIDs)
	for i, result := range updated {
		items[indexes[i]] = result
	}
	status = "skipped"
	for _, item := range items {
		if item.Status == "success" {
			status = "success"
			break
		}
	}
	if enhanceErr != nil {
		status = "failed"
	}
	persistErr := s.updateJobResult(id, func(result *PipelineIngestResult) {
		result.CloudSubtitleItems = items
		if len(items) != 0 {
			result.CloudSubtitles = &items[0]
		}
		result.CloudSubtitleStatus = status
		if enhanceErr != nil {
			result.CloudSubtitleError = enhanceErr.Error()
		}
	})
	if persistErr != nil && s.log != nil {
		s.log.Warn("pipeline cloud subtitle result persistence failed", zap.String("job_id", id), zap.Error(persistErr))
	}
	if enhanceErr != nil && s.log != nil {
		s.log.Warn("pipeline cloud subtitle enhancement failed", zap.String("job_id", id), zap.Error(enhanceErr))
	}
}
