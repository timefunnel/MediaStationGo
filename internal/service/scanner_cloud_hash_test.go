package service

import (
	"testing"
	"time"

	"github.com/ShukeBta/MediaStationGo/internal/model"
)

func TestCloudScanBackfillsSHA1AndInvalidatesChangedIdentity(t *testing.T) {
	scanner, repos := newScannerTestEnv(t)
	lib := model.Library{Name: "test", Path: "cloud://openlist/test", Type: "movie"}
	if err := repos.DB.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	ref := "/test/movie.mkv"
	path := cloudMediaPath("openlist", ref)
	m := model.Media{LibraryID: lib.ID, Title: "movie", Path: path, STRMURL: BuildRelativeCloudPlayURL("openlist", ref), SizeBytes: 1024, Width: 1920, VideoCodec: "h264", MediaProbeVersion: mediaProbeMetadataVersion}
	if err := repos.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	for index, hash := range []string{testSharedSHA1, testSharedSHA1, "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF"} {
		existing, err := scanner.existingCloudMediaSnapshot(t.Context(), lib.ID)
		if err != nil {
			t.Fatal(err)
		}
		res := &ScanResult{}
		scanner.ingestCloudFile(t.Context(), &lib, "", "openlist", ref, path, "movie.mkv", 1024, hash, nil, existing, nil, res, 0, nil)
		m = model.Media{Base: model.Base{ID: m.ID}}
		if err := repos.DB.First(&m, "id = ?", m.ID).Error; err != nil {
			t.Fatal(err)
		}
		if m.UpstreamSHA1 != hash {
			t.Fatalf("hash lost: %+v", m)
		}
		if index == 1 {
			if res.Skipped != 1 {
				t.Fatalf("unchanged scan not skipped: %+v", res)
			}
			if err := repos.DB.Model(&m).Updates(map[string]any{"shared_media_info_status": "hit", "shared_media_info_source": "p115center", "shared_media_info_checked_at": time.Now()}).Error; err != nil {
				t.Fatal(err)
			}
		} else if res.Updated != 1 {
			t.Fatalf("hash not backfilled/updated: %+v", res)
		}
		if index == 0 && (m.Width != 1920 || m.MediaProbeVersion != mediaProbeMetadataVersion) {
			t.Fatal("backfill lost probe fields")
		}
		if index == 2 && (m.Width != 0 || m.MediaProbeVersion != 0 || m.SharedMediaInfoStatus != "" || m.SharedMediaInfoCheckedAt != nil) {
			t.Fatalf("changed hash retained stale data: %+v", m)
		}
	}
}

func TestCloudScanAppliesSizedMediaJSONWithoutChangingIdentityOrProbeVersion(t *testing.T) {
	scanner, repos := newScannerTestEnv(t)
	lib := model.Library{Name: "test", Path: "cloud://openlist/test", Type: "movie"}
	if err := repos.DB.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	meta, err := metadataFromEmbyMediaInfo([]byte(testEmbyMediaJSON))
	if err != nil {
		t.Fatal(err)
	}
	meta = mergeCloudMetadata(&LocalMetadata{Title: "my title"}, meta)
	meta = mergeCloudEpisodeMetadata(meta, &LocalMetadata{})
	for _, size := range []int64{1024, 2048} {
		ref := "/test/matched.mkv"
		if size == 2048 {
			ref = "/test/mismatch.mkv"
		}
		res := &ScanResult{}
		scanner.ingestCloudFile(t.Context(), &lib, "", "openlist", ref, cloudMediaPath("openlist", ref), "movie.mkv", size, testSharedSHA1, meta, nil, nil, res, 0, nil)
		var got model.Media
		if err := repos.DB.First(&got, "path = ?", cloudMediaPath("openlist", ref)).Error; err != nil {
			t.Fatal(err)
		}
		if got.Title != "my title" || got.MediaProbeVersion != 0 {
			t.Fatalf("identity/probe polluted: %+v", got)
		}
		if size == 1024 && (got.Width != 3840 || got.DurationSec != 3600 || res.ErrorCount != 0) {
			t.Fatalf("valid sidecar not applied: %+v %+v", got, res)
		}
		if size == 2048 && (got.Width != 0 || res.ErrorCount != 1) {
			t.Fatalf("mismatched sidecar applied: %+v %+v", got, res)
		}
	}
}
