package cloud

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenListListGetsSHA1WithoutExtraRequests(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		hash    string
		wantErr bool
	}{{hash, false}, {"", false}, {"broken", true}} {
		t.Run(tc.hash, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/api/fs/list" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
					return
				}
				var payload struct {
					Refresh bool `json:"refresh"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if payload.Refresh {
					t.Error("hash collection forced refresh")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"total": 2, "content": []any{
					map[string]any{"name": "movie.mkv", "size": 1024, "hash_info": map[string]any{"sha1": tc.hash}},
					map[string]any{"name": "nohash.mkv", "size": 2048},
				}}})
			}))
			defer srv.Close()
			provider, err := New(TypeOpenList, map[string]any{"server": srv.URL, "token": "synthetic-token"}, srv.Client())
			if err != nil {
				t.Fatal(err)
			}
			entries, err := provider.List(t.Context(), "/test")
			if (err != nil) != tc.wantErr || calls != 1 {
				t.Fatalf("entries=%+v calls=%d err=%v", entries, calls, err)
			}
			if !tc.wantErr && (len(entries) != 2 || entries[0].SHA1 != strings.ToUpper(tc.hash) || entries[1].SHA1 != "") {
				t.Fatalf("entries=%+v", entries)
			}
		})
	}
}
