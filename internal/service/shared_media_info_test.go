package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
)

const testSharedSHA1 = "0123456789ABCDEF0123456789ABCDEF01234567"
const testEmbyMediaJSON = `[{"MediaSourceInfo":{"Size":1024,"Container":"mkv","RunTimeTicks":36000000000,"Bitrate":30000000,"Path":"/private/ignored.mkv","MediaStreams":[{"Type":"Video","Codec":"hevc","Width":3840,"Height":2160,"BitDepth":10,"AverageFrameRate":23.976,"VideoRange":"HDR","VideoRangeType":"HDR10","Profile":"Main 10","BitRate":28000000},{"Type":"Audio","Codec":"truehd","Channels":8,"ChannelLayout":"7.1","SampleRate":48000,"BitRate":2000000},{"Type":"Subtitle","Codec":"srt","Path":"/private/ignored.srt","IsExternal":true}]},"Chapters":[{"StartPositionTicks":100}]}]`

type sharedInfoRoundTripper func(*http.Request) (*http.Response, error)

func (f sharedInfoRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func encodeTestSharedInfo(t *testing.T, body string) string {
	t.Helper()
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(compressed.Bytes())
}

func newSharedInfoTestService(t *testing.T, status int, body string) (*SharedMediaInfoService, *int) {
	t.Helper()
	db := newServiceTestDB(t, &model.Media{}, &model.SharedMediaInfoLookup{})
	s := NewSharedMediaInfoService(repository.New(db))
	calls := new(int)
	s.client.Transport = sharedInfoRoundTripper(func(r *http.Request) (*http.Response, error) {
		*calls++
		if r.URL.String() != sharedMediaInfoEndpoint || r.Method != "POST" {
			t.Fatalf("unexpected outbound request: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Fatal("credentials sent to shared service")
		}
		var payload struct {
			SHA1s []string `json:"sha1s"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.SHA1s) != 1 || payload.SHA1s[0] != testSharedSHA1 {
			t.Fatalf("hashes not deduplicated: %+v", payload)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	return s, calls
}

func seedSharedInfoMedia(t *testing.T, s *SharedMediaInfoService, name string) model.Media {
	t.Helper()
	m := model.Media{Title: name, LibraryID: "library", Path: "cloud://openlist/test/" + name + ".mkv", UpstreamSHA1: testSharedSHA1, SizeBytes: 1024}
	if err := s.repo.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	return m
}

func sharedInfoBody(t *testing.T, data any) string {
	t.Helper()
	body, err := json.Marshal([]any{map[string]any{"sha1": testSharedSHA1, "data": data}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestSharedMediaInfoBatchDedupPreservesExistingAndNeverMarksProbeComplete(t *testing.T) {
	s, calls := newSharedInfoTestService(t, 200, sharedInfoBody(t, encodeTestSharedInfo(t, testEmbyMediaJSON)))
	first := seedSharedInfoMedia(t, s, "a")
	seedSharedInfoMedia(t, s, "b")
	if err := s.repo.DB.Model(&first).Updates(map[string]any{"video_codec": "existing-codec", "tm_db_id": 123}).Error; err != nil {
		t.Fatal(err)
	}
	invalidated := 0
	s.cacheInvalidator = func(_ context.Context) { invalidated++ }
	report, err := s.Fill(t.Context(), "library", 100)
	if err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || report.Hashes != 1 || report.Updated != 2 || report.Selected != 2 || invalidated != 1 {
		t.Fatalf("calls=%d report=%+v", *calls, report)
	}
	var got model.Media
	if err := s.repo.DB.First(&got, "id = ?", first.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.DurationSec != 3600 || got.Width != 3840 || got.VideoCodec != "existing-codec" || got.AudioChannels != 8 || got.VideoRange != "HDR10" || got.MediaProbeVersion != 0 || got.TMDbID != 123 {
		t.Fatalf("incorrect fill: %+v", got)
	}
	if got.SharedMediaInfoSource != "p115center" {
		t.Fatalf("source=%s", got.SharedMediaInfoSource)
	}
	var lookup model.SharedMediaInfoLookup
	if err := s.repo.DB.First(&lookup).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lookup.TechnicalJSON, "private") || strings.Contains(lookup.TechnicalJSON, "Chapters") {
		t.Fatal("foreign paths or chapters persisted")
	}
	// New copies reuse persisted same-file information without another request.
	seedSharedInfoMedia(t, s, "c")
	report, err = s.Fill(t.Context(), "library", 100)
	if err != nil || *calls != 1 || report.Updated != 1 || report.Requests != 0 || report.Items[0].Source != "local" {
		t.Fatalf("local reuse: report=%+v err=%v calls=%d", report, err, *calls)
	}
}

func TestSharedMediaInfoNegativeAndErrorStatesAreDurable(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		http             int
		wantErr          bool
	}{
		{"miss", sharedInfoBody(t, nil), "miss", 200, false},
		{"size mismatch", sharedInfoBody(t, encodeTestSharedInfo(t, strings.ReplaceAll(testEmbyMediaJSON, `"Size":1024`, `"Size":1025`))), "invalid", 200, false},
		{"invalid encoding", sharedInfoBody(t, "bad base64"), "invalid", 200, false},
		{"rate limited", "{}", "error", 429, true},
		{"missing response", "[]", "error", 200, true},
		{"missing data", fmt.Sprintf(`[{"sha1":%q}]`, testSharedSHA1), "error", 200, true},
		{"bad json", "{}", "error", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, calls := newSharedInfoTestService(t, tc.http, tc.body)
			m := seedSharedInfoMedia(t, s, "a")
			report, err := s.Fill(t.Context(), "", 100)
			if (err != nil) != tc.wantErr || report.Items[0].Status != tc.want || report.Updated != 0 {
				t.Fatalf("report=%+v err=%v", report, err)
			}
			var got model.Media
			if err := s.repo.DB.First(&got, "id = ?", m.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.Width != 0 || got.MediaProbeVersion != 0 {
				t.Fatalf("unverified data applied: %+v", got)
			}
			seedSharedInfoMedia(t, s, "copy")
			report, err = s.Fill(t.Context(), "", 100)
			if err != nil || *calls != 1 || report.Requests != 0 || report.CacheHits != 1 || report.Items[0].Status != tc.want {
				t.Fatalf("cache repeat: report=%+v err=%v calls=%d", report, err, *calls)
			}
		})
	}
}

func TestSharedMediaInfoMissingHashAndSnapshotNeverFetch(t *testing.T) {
	s, calls := newSharedInfoTestService(t, 500, "")
	m := seedSharedInfoMedia(t, s, "missing")
	if err := s.repo.DB.Model(&m).Update("upstream_sha1", "").Error; err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(t.Context(), "")
	if err != nil || snap.MissingHash != 1 || snap.Eligible != 0 {
		t.Fatalf("snapshot=%+v err=%v", snap, err)
	}
	report, err := s.Fill(t.Context(), "", 200)
	if err != nil || *calls != 0 || report.Selected != 0 {
		t.Fatalf("report=%+v err=%v calls=%d", report, err, *calls)
	}
}

func TestSharedMediaInfoRechecksIdentityAndSerializesRequests(t *testing.T) {
	s, calls := newSharedInfoTestService(t, 200, sharedInfoBody(t, encodeTestSharedInfo(t, testEmbyMediaJSON)))
	m := seedSharedInfoMedia(t, s, "changed")
	transport := s.client.Transport
	s.client.Transport = sharedInfoRoundTripper(func(req *http.Request) (*http.Response, error) {
		if err := s.repo.DB.Model(&m).Update("size_bytes", 2048).Error; err != nil {
			t.Fatal(err)
		}
		if report, err := s.Fill(t.Context(), "", 100); err == nil || report.Requests != 0 {
			t.Fatal("concurrent fill was allowed")
		}
		return transport.RoundTrip(req)
	})
	report, err := s.Fill(t.Context(), "", 100)
	if err != nil || report.Updated != 0 || report.Items[0].Status != "changed" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if _, err := s.Fill(t.Context(), "", 100); err == nil || *calls != 1 {
		t.Fatal("request cooldown not enforced")
	}
}

func TestSharedMediaInfoCacheHitWithoutLocalDonorAndNegativeExpiry(t *testing.T) {
	s, calls := newSharedInfoTestService(t, 200, sharedInfoBody(t, nil))
	m := seedSharedInfoMedia(t, s, "a")
	technical, err := parseEmbyMediaInfo([]byte(testEmbyMediaJSON), 1024)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(technical)
	if err != nil {
		t.Fatal(err)
	}
	cache := model.SharedMediaInfoLookup{SHA1: testSharedSHA1, SizeBytes: 1024, Status: "hit", TechnicalJSON: string(data), CheckedAt: time.Now().Add(-30 * 24 * time.Hour)}
	if err := s.repo.DB.Create(&cache).Error; err != nil {
		t.Fatal(err)
	}
	report, err := s.Fill(t.Context(), "", 100)
	if err != nil || report.CacheHits != 1 || report.Updated != 1 || *calls != 0 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if err := s.repo.DB.Model(&m).Updates(map[string]any{"width": 0, "shared_media_info_checked_at": time.Now().Add(-8 * 24 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.repo.DB.Model(&cache).Updates(map[string]any{"status": "miss", "technical_json": "", "checked_at": time.Now().Add(-8 * 24 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	report, err = s.Fill(t.Context(), "", 100)
	if err != nil || report.Requests != 1 || *calls != 1 || report.Items[0].Status != "miss" {
		t.Fatalf("expired: report=%+v err=%v", report, err)
	}
}

func TestSharedMediaInfoDecoderRejectsAmbiguousAndOversizedData(t *testing.T) {
	for _, body := range []string{"[]", "{}", `[{},{}]`, strings.ReplaceAll(testEmbyMediaJSON, `"Size":1024`, `"Size":0`), strings.ReplaceAll(testEmbyMediaJSON, `"Width":3840`, `"Width":-1`)} {
		if _, err := parseEmbyMediaInfo([]byte(body), 1024); err == nil {
			t.Fatalf("accepted invalid body: %s", body)
		}
	}
	if _, err := decodeSharedMediaInfo(encodeTestSharedInfo(t, strings.Repeat(" ", maxSharedMediaInfoBytes+1)), 1024); err == nil {
		t.Fatal("accepted decompression bomb")
	}
	if _, err := decodeSharedMediaInfo(base64.StdEncoding.EncodeToString([]byte("not gzip")), 1024); err == nil {
		t.Fatal("accepted invalid gzip")
	}
	for _, body := range []string{
		fmt.Sprintf(`[{"sha1":%q,"data":null},{"sha1":%q,"data":null}]`, testSharedSHA1, testSharedSHA1),
		`[{"sha1":"FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF","data":null}]`,
	} {
		s, _ := newSharedInfoTestService(t, 200, body)
		if _, err := s.fetch(t.Context(), []string{testSharedSHA1}); err == nil {
			t.Fatal("accepted unrelated or duplicate response")
		}
	}
}

func TestSharedMediaInfoBoundsBatchAndSendsOnlyDeduplicatedHashes(t *testing.T) {
	s, _ := newSharedInfoTestService(t, 200, "")
	var rows []model.Media
	for i := 0; i < 205; i++ {
		rows = append(rows, model.Media{Title: fmt.Sprintf("movie-%d", i), LibraryID: "selected", Path: fmt.Sprintf("cloud://openlist/test/%d.mkv", i), UpstreamSHA1: fmt.Sprintf("%040X", i+1), SizeBytes: 1024})
	}
	rows = append(rows, model.Media{Title: "other library", LibraryID: "excluded", Path: "cloud://openlist/excluded/movie.mkv", UpstreamSHA1: testSharedSHA1, SizeBytes: 1024})
	if err := s.repo.DB.CreateInBatches(rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.client.Transport = sharedInfoRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		var payload map[string][]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload) != 1 || len(payload["sha1s"]) != 200 {
			t.Fatalf("unexpected payload fields or size: %+v", payload)
		}
		seen := map[string]bool{}
		var response []map[string]any
		for _, hash := range payload["sha1s"] {
			if seen[hash] || hash == testSharedSHA1 {
				t.Fatal("duplicate or out of scope hash")
			}
			seen[hash] = true
			response = append(response, map[string]any{"sha1": hash, "data": nil})
		}
		body, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{}}, nil
	})
	report, err := s.Fill(t.Context(), "selected", 200)
	if err != nil || report.Selected != 200 || len(report.Items) != 200 || report.Requests != 1 || calls != 1 {
		t.Fatalf("report=%+v err=%v calls=%d", report, err, calls)
	}
	snap, err := s.Snapshot(t.Context(), "selected")
	if err != nil || snap.Eligible != 5 || snap.Counts["miss"] != 200 {
		t.Fatalf("snapshot=%+v err=%v", snap, err)
	}
}
