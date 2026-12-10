package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
	"github.com/ShukeBta/MediaStationGo/internal/service/cloud"
	"go.uber.org/zap"
)

func TestCloudSubtitleIndexPlansSharedDirectoriesAndExposesUncachedTracks(t *testing.T) {
	media := []model.Media{
		{Base: model.Base{ID: "index-e1"}, Path: "cloud://openlist/Synthetic/S1/Show.S01E01.mkv"},
		{Base: model.Base{ID: "index-e2"}, Path: "cloud://openlist/Synthetic/S1/Show.S01E02.mkv"},
		{Base: model.Base{ID: "index-e3"}, Path: "cloud://openlist/Synthetic/S1/Show.S01E03.mkv"},
		{Base: model.Base{ID: "index-s2"}, Path: "cloud://openlist/Synthetic/S2/Show.S02E01.mkv"},
	}
	parents, err := CloudSubtitleIndexDirectories(media, nil)
	if err != nil || len(parents) != 2 {
		t.Fatalf("shared parent directories=%+v err=%v", parents, err)
	}
	listings := []CloudSubtitleDirectoryEntries{
		{CloudSubtitleDirectoryRef: CloudSubtitleDirectoryRef{Provider: "openlist", Ref: "Synthetic/S1"}, Entries: []cloud.FileEntry{
			{ID: "/Synthetic/S1/Show.S01E01.mkv", Name: "Show.S01E01.mkv"},
			{ID: "/Synthetic/S1/Show.S01E02.mkv", Name: "Show.S01E02.mkv"},
			{ID: "/Synthetic/S1/Show.S01E03.mkv", Name: "Show.S01E03.mkv"},
			{ID: "/Synthetic/S1/Show.S01E01.zh.ass", Name: "Show.S01E01.zh.ass"},
			{ID: "/Synthetic/S1/Show.S01E010.zh.srt", Name: "Show.S01E010.zh.srt"},
			{ID: "/Synthetic/S1/Subtitles", Name: "Subtitles", IsDir: true},
		}},
		{CloudSubtitleDirectoryRef: CloudSubtitleDirectoryRef{Provider: "openlist", Ref: "Synthetic/S2"}, Entries: []cloud.FileEntry{
			{ID: "/Synthetic/S2/Show.S02E01.zh.srt", Name: "Show.S02E01.zh.srt"},
		}},
	}
	withSubdirectory, err := CloudSubtitleIndexDirectories(media, listings)
	if err != nil || len(withSubdirectory) != 3 {
		t.Fatalf("subtitle subdirectory plan=%+v err=%v", withSubdirectory, err)
	}
	if indices, err := BuildCloudSubtitleIndices(t.Context(), media, listings); err == nil || indices != nil {
		t.Fatalf("incomplete listing was treated as success: indices=%+v err=%v", indices, err)
	}
	listings = append(listings, CloudSubtitleDirectoryEntries{CloudSubtitleDirectoryRef: CloudSubtitleDirectoryRef{Provider: "openlist", Ref: "/Synthetic/S1/Subtitles"}, Entries: []cloud.FileEntry{
		{ID: "/Synthetic/S1/Subtitles/Show.S01E02.zh.srt", Name: "Show.S01E02.zh.srt"},
		{ID: "/Synthetic/S1/Subtitles/Other.zh.srt", Name: "Other.zh.srt"},
	}})
	indices, err := BuildCloudSubtitleIndices(t.Context(), media, listings)
	if err != nil || len(indices) != len(media) {
		t.Fatalf("indices=%+v err=%v", indices, err)
	}
	db := newServiceTestDB(t, &model.Media{})
	if err := db.Create(&media).Error; err != nil {
		t.Fatal(err)
	}
	subtitle := NewSubtitleService(zap.NewNop(), repository.New(db))
	subtitle.SetMaterializedCacheDir(t.TempDir())
	for i, index := range indices {
		want := 1
		if i == 2 {
			want = 0
		}
		if len(index.Tracks) != want || (want == 0) != (index.CachedAt != "") {
			t.Fatalf("media %s index=%+v", media[i].ID, index)
		}
		if err := saveMaterializedSubtitleIndex(subtitle.materializedCacheDir, &index); err != nil {
			t.Fatal(err)
		}
		files, err := filepath.Glob(filepath.Join(subtitle.materializedCacheDir, media[i].ID, "cloud-*"))
		if err != nil || len(files) != 0 {
			t.Fatalf("index-only operation created subtitle content: %v err=%v", files, err)
		}
		tracks, err := subtitle.DiscoverStrict(t.Context(), media[i].ID)
		if err != nil || len(tracks) != want {
			t.Fatalf("uncached tracks=%+v err=%v", tracks, err)
		}
		if want > 0 && (!strings.Contains(index.Tracks[0].Name, strings.TrimSuffix(filepath.Base(media[i].Path), ".mkv")) || !strings.HasPrefix(tracks[0].Path, "materialized-subtitle://")) {
			t.Fatalf("wrong episode or stream path: index=%+v tracks=%+v", index, tracks)
		}
		_, _, current := subtitle.currentMaterializedCloudSubtitles(media[i], "openlist")
		if current != (want == 0) {
			t.Fatalf("index-only positive result was marked fully cached: %s", media[i].ID)
		}
	}
}

func TestCloudSubtitleIndexRejectsDuplicateMediaAndCanceledWork(t *testing.T) {
	item := model.Media{Base: model.Base{ID: "index-duplicate"}, Path: "cloud://openlist/Synthetic/Movie.mkv"}
	if _, err := CloudSubtitleIndexDirectories([]model.Media{item, item}, nil); err == nil {
		t.Fatal("duplicate media scope accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if indices, err := BuildCloudSubtitleIndices(ctx, []model.Media{item}, nil); err == nil || indices != nil {
		t.Fatalf("canceled work returned indices=%+v err=%v", indices, err)
	}
}
