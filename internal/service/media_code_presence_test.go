package service

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/ShukeBta/MediaStationGo/internal/config"
	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
)

func newCodePresenceServiceFixture(t testing.TB) (*MediaService, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.AutoMigrate(&model.Library{}, &model.Media{}); err != nil {
		t.Fatal(err)
	}
	library := model.Library{Base: model.Base{ID: "adult"}, Name: "Fixtures", Path: "/fixture", Type: "adult", Enabled: true}
	if err := db.Create(&library).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewMediaService(&config.Config{}, zap.NewNop(), repository.New(db))
	cache := NewRuntimeCacheService(&config.Config{}, zap.NewNop())
	t.Cleanup(func() { _ = cache.Close() })
	return svc.SetRuntimeCache(cache), db
}

func TestCodePresenceCacheUsesMediaRevisionAndVisibility(t *testing.T) {
	svc, db := newCodePresenceServiceFixture(t)
	item := model.Media{LibraryID: "adult", OriginalName: "MIDV-699", Title: "Fixture", Path: "/fixture/MIDV-699-LTX.mp4", SizeBytes: 987, NSFW: true}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	var mediaQueries atomic.Int32
	if err := db.Callback().Query().Before("gorm:query").Register("count_presence_media", func(tx *gorm.DB) {
		if tx.Statement.Table == "media" {
			mediaQueries.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		items, err := svc.FindVisibleCodePresence(t.Context(), "adult", []string{"MIDV-699"}, MediaVisibility{IncludeNSFW: true})
		if err != nil || len(items) != 1 || !items[0].Present {
			t.Fatalf("items=%#v err=%v", items, err)
		}
	}
	if mediaQueries.Load() != 1 {
		t.Fatalf("media reads=%d, want one shared summary", mediaQueries.Load())
	}
	if err := db.Delete(&item).Error; err != nil {
		t.Fatal(err)
	}
	svc.invalidateMediaCache(t.Context())
	items, err := svc.FindVisibleCodePresence(t.Context(), "adult", []string{"MIDV-699"}, MediaVisibility{IncludeNSFW: true})
	if err != nil || items[0].Present || mediaQueries.Load() != 2 {
		t.Fatalf("deleted source cached as present: items=%#v reads=%d err=%v", items, mediaQueries.Load(), err)
	}
	if _, err := svc.FindVisibleCodePresence(t.Context(), "adult", []string{"MIDV-699"}, MediaVisibility{}); err != ErrMediaNotFound {
		t.Fatalf("hidden adult library: err=%v", err)
	}
}

func TestCodePresenceSourceLabelsAndMetadataIdentity(t *testing.T) {
	index := summarizeMediaCodes([]model.Media{
		{OriginalName: "MIDV-699", Path: "/LTX/MIDV-700-original.mp4", SizeBytes: 5},
		{OriginalName: "MIDV-701", Path: "/fixture/MIDV-701-%4c%54%58.mp4", SizeBytes: 6},
		{OriginalName: "MIDV-702", Path: "/fixture/100%raw-MIDV-702-ltx.mp4"},
		{OriginalName: "MIDV-703", Path: "/fixture/%4c%54%58%2fMIDV-703-original.mp4"},
		{OriginalName: "MIDV-704", Path: "/fixture/MIDV-704-FLTX.mp4"},
	})
	if _, exists := index["MIDV-700"]; exists {
		t.Fatal("release path overrode metadata code")
	}
	for _, code := range []string{"MIDV-699", "MIDV-703", "MIDV-704"} {
		if len(index[code].SourceTags) != 0 {
			t.Fatalf("incorrect source label for %s: %#v", code, index[code])
		}
	}
	for _, code := range []string{"MIDV-701", "MIDV-702"} {
		if !reflect.DeepEqual(index[code].SourceTags, []string{"LTX"}) {
			t.Fatalf("missing source label for %s: %#v", code, index[code])
		}
	}
}

func BenchmarkMediaCodePresence60(b *testing.B) {
	for _, cached := range []bool{false, true} {
		b.Run(fmt.Sprintf("cached=%t", cached), func(b *testing.B) {
			svc, db := newCodePresenceServiceFixture(b)
			rows := make([]model.Media, 15000)
			for i := range rows {
				code := fmt.Sprintf("TST-%05d", i)
				rows[i] = model.Media{LibraryID: "adult", OriginalName: code, Title: "Fixture", Path: "/fixture/" + code + "-LTX.mp4", SizeBytes: int64(i + 1), NSFW: true}
			}
			if err := db.CreateInBatches(&rows, 250).Error; err != nil {
				b.Fatal(err)
			}
			codes := make([]string, 60)
			for i := range codes {
				codes[i] = fmt.Sprintf("TST-%05d", i*100)
			}
			if !cached {
				svc.cache = nil
			} else if _, err := svc.FindVisibleCodePresence(context.Background(), "adult", codes, MediaVisibility{IncludeNSFW: true}); err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			for range b.N {
				items, err := svc.FindVisibleCodePresence(context.Background(), "adult", codes, MediaVisibility{IncludeNSFW: true})
				if err != nil || len(items) != 60 || !items[59].Present {
					b.Fatalf("incomplete batch: items=%d err=%v", len(items), err)
				}
			}
		})
	}
}
