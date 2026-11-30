package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/ShukeBta/MediaStationGo/internal/config"
	"github.com/ShukeBta/MediaStationGo/internal/middleware"
	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/repository"
	"github.com/ShukeBta/MediaStationGo/internal/service"
)

func newCodePresenceTestService(t testing.TB) (*service.Container, *gorm.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.Library{}, &model.Media{}, &model.Setting{}, &model.PlayProfile{}); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(db)
	records := []any{
		&model.User{Base: model.Base{ID: "viewer"}, Username: "viewer", PasswordHash: "test-hash", Role: "user", AllowedLibraryIDs: []string{"adult"}},
		&model.Library{Base: model.Base{ID: "adult"}, Name: "Adult fixtures", Type: "adult", Path: "/fixture", Enabled: true},
		&model.Library{Base: model.Base{ID: "other"}, Name: "Other fixtures", Type: "adult", Path: "/other", Enabled: true},
	}
	for _, record := range records {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.User{}).Where("id = ?", "viewer").Update("hide_adult", false).Error; err != nil {
		t.Fatal(err)
	}
	cache := service.NewRuntimeCacheService(&config.Config{}, zap.NewNop())
	t.Cleanup(func() { _ = cache.Close() })
	return &service.Container{
		Repo: repos, Media: service.NewMediaService(&config.Config{}, zap.NewNop(), repos).SetRuntimeCache(cache),
	}, db
}

func requestCodePresence(t testing.TB, svc *service.Container, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(middleware.CtxUserID, "viewer")
	c.Set(middleware.CtxUserRole, "user")
	c.Request = httptest.NewRequest(http.MethodPost, "/api/media/code-presence", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	mediaCodePresenceHandler(svc)(c)
	return w
}

func TestCodePresenceIncludesAllVisibleSourceVersions(t *testing.T) {
	svc, db := newCodePresenceTestService(t)
	rows := []model.Media{
		{LibraryID: "adult", Title: "Metadata title", OriginalName: "MIDV-699", Path: "/fixture/489155.com@MIDV-699-LTX.mp4", SizeBytes: 24812003082, NSFW: true},
		{LibraryID: "adult", Title: "Other version", OriginalName: "MIDV-699", Path: "/fixture/MIDV-699-original.mp4", SizeBytes: 8000000000, NSFW: true},
		{LibraryID: "adult", Title: "Duplicate size", OriginalName: "MIDV-699", Path: "/fixture/MIDV-699-copy.mp4", SizeBytes: 8000000000, NSFW: true},
		{LibraryID: "adult", Title: "No file size", OriginalName: "FC2-PPV-1234567", Path: "/fixture/FC2-PPV-1234567.mp4", NSFW: true},
		{LibraryID: "adult", Title: "LTX in parent only", OriginalName: "ABW-087", Path: "/fixture/LTX/ABW-087-original.mp4", SizeBytes: 9879061819, NSFW: true},
		{LibraryID: "other", Title: "Outside scope", OriginalName: "MIDV-700", Path: "/other/MIDV-700-LTX.mp4", SizeBytes: 123, NSFW: true},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	w := requestCodePresence(t, svc, `{"library_id":"adult","codes":["midv699","MIDV-699","MIDV-699","MIDV-6990","FC2-1234567","ABW-087","MIDV-700"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var response struct {
		LibraryID string                      `json:"library_id"`
		Items     []service.MediaCodePresence `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.LibraryID != "adult" || len(response.Items) != 6 {
		t.Fatalf("unexpected response %#v", response)
	}
	for _, item := range response.Items[:2] {
		if !item.Present || !reflect.DeepEqual(item.SizesBytes, []int64{8000000000, 24812003082}) || !reflect.DeepEqual(item.SourceTags, []string{"LTX"}) {
			t.Fatalf("incomplete source versions: %#v", item)
		}
	}
	if response.Items[2].Present || response.Items[5].Present {
		t.Fatalf("prefix or other-library false positive: %#v", response.Items)
	}
	if !response.Items[3].Present || len(response.Items[3].SizesBytes) != 0 {
		t.Fatalf("missing-size FC2 source: %#v", response.Items[3])
	}
	if !response.Items[4].Present || len(response.Items[4].SourceTags) != 0 {
		t.Fatalf("parent directory used as source label: %#v", response.Items[4])
	}
	for _, private := range [][]byte{[]byte("/fixture"), []byte("489155.com"), []byte("original_name"), []byte("path")} {
		if bytes.Contains(w.Body.Bytes(), private) {
			t.Fatalf("private source metadata exposed: %q", private)
		}
	}
}

func TestCodePresenceRejectsInvalidRequestsAndHiddenLibraries(t *testing.T) {
	svc, db := newCodePresenceTestService(t)
	for _, body := range []string{
		`{"library_id":"","codes":["MIDV-699"]}`,
		`{"library_id":"adult","codes":[]}`,
		`{"library_id":"adult","codes":[""]}`,
		`{"library_id":"adult","codes":["not a work code"]}`,
		`{"library_id":"adult","codes":[123]}`,
		`[]`,
	} {
		if w := requestCodePresence(t, svc, body); w.Code != http.StatusBadRequest {
			t.Fatalf("body=%s status=%d response=%s", body, w.Code, w.Body.String())
		}
	}
	codes := make([]string, 101)
	for i := range codes {
		codes[i] = "MIDV-699"
	}
	oversized, err := json.Marshal(mediaCodePresenceRequest{LibraryID: "adult", Codes: codes})
	if err != nil {
		t.Fatal(err)
	}
	if w := requestCodePresence(t, svc, string(oversized)); w.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch status=%d", w.Code)
	}
	for _, library := range []string{"other", "missing"} {
		w := requestCodePresence(t, svc, `{"library_id":"`+library+`","codes":["MIDV-699"]}`)
		if w.Code != http.StatusNotFound {
			t.Fatalf("library=%s status=%d", library, w.Code)
		}
	}
	if err := db.Model(&model.User{}).Where("id = ?", "viewer").Update("hide_adult", true).Error; err != nil {
		t.Fatal(err)
	}
	if w := requestCodePresence(t, svc, `{"library_id":"adult","codes":["MIDV-699"]}`); w.Code != http.StatusNotFound {
		t.Fatalf("adult-hidden status=%d response=%s", w.Code, w.Body.String())
	}
}

func TestCodePresenceAcceptsLTXHomepageBatch(t *testing.T) {
	svc, db := newCodePresenceTestService(t)
	rows := []model.Media{
		{LibraryID: "adult", OriginalName: "28DDH-021", Path: "/fixture/28DDH-021-LTX.mp4", SizeBytes: 1024, NSFW: true},
		{LibraryID: "adult", OriginalName: "459TEN-054", Path: "/fixture/459TEN-054.mp4", SizeBytes: 2048, NSFW: true},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	// Real homepage codes include numeric studio prefixes in the same batch.
	codes := strings.Fields("ABW-087 CAWD-243 IPX-708 IPX-697 START-257 IPX-811 AVOP-001 ABW-153 MIDA-039 MUKD-586 START-404 SUPD-135 MLW-2004 NHDTB-201 MEYD-519 AKA-024 WAAA-258 SSIS-455 MIDV-533 SSIS-375 HTMS-114 ZEX-068 IPZ-275 SSIS-806 IPZZ-034 EYAN-181 NHDTC-271 JUR-477 ENKI-043 28DDH-021 VICD-377 IPZ-462 HMGL-067 HMGL-064 START-398 459TEN-054 SSIS-665 SSPD-172 MISM-225 ADN-203 AVOP-381 HMGL-153 BOKD-045 KAWD-701 ABP-369 IPZ-154 SOE-110 DVAJ-297 SONE-201 SONE-575 DASD-318 SSNI-378 DOCP-235 REAL-628 FSDSS-424 IPZ-405 MIAB-215 WAAA-313 IPX-743 DSOD-142")
	body, err := json.Marshal(mediaCodePresenceRequest{LibraryID: "adult", Codes: codes})
	if err != nil {
		t.Fatal(err)
	}
	w := requestCodePresence(t, svc, string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d response=%s", w.Code, w.Body.String())
	}
	var response struct {
		Items []service.MediaCodePresence `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 60 {
		t.Fatalf("items=%d, want all 60 codes", len(response.Items))
	}
	for i, item := range response.Items {
		if item.Code != codes[i] {
			t.Fatalf("code order changed at %d: %#v", i, item)
		}
		switch item.Code {
		case "28DDH-021":
			if !item.Present || !reflect.DeepEqual(item.SizesBytes, []int64{1024}) || !reflect.DeepEqual(item.SourceTags, []string{"LTX"}) {
				t.Fatalf("numeric prefix source lost: %#v", item)
			}
		case "459TEN-054":
			if !item.Present || !reflect.DeepEqual(item.SizesBytes, []int64{2048}) || len(item.SourceTags) != 0 {
				t.Fatalf("numeric prefix source lost: %#v", item)
			}
		default:
			if item.Present {
				t.Fatalf("unrelated source matched: %#v", item)
			}
		}
	}
}
