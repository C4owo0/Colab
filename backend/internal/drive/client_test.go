package drive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/media-vault/backend/internal/credstore"
)

func TestStreamProxyRangeAnd401RefreshRetry(t *testing.T) {
	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
	var refreshCalls atomic.Int32

	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "fresh-token-2",
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/drive/v3/files/file-4k-1":
			auth := r.Header.Get("Authorization")
			if auth == "Bearer expired-token-1" {
				http.Error(w, "invalid credentials", http.StatusUnauthorized)
				return
			}
			if auth != "Bearer fresh-token-2" {
				http.Error(w, "unexpected auth: "+auth, http.StatusForbidden)
				return
			}
			rng := r.Header.Get("Range")
			if rng == "bytes=10-19" {
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 10-19/%d", len(payload)))
				w.Header().Set("Content-Length", "10")
				w.WriteHeader(http.StatusPartialContent)
				if r.Method != http.MethodHead {
					_, _ = w.Write(payload[10:20])
				}
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		case "/drive/v3/about":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"storageQuota": map[string]string{
					"limit":        "5497558138880", // 5 TB
					"usage":        "4947802324992", // 90%
					"usageInDrive": "4947802324992",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGoogle.Close()

	tokenFile := filepath.Join(t.TempDir(), "token.json")
	fs := credstore.NewFileStore(tokenFile)
	client := NewClient("cid", "csec", "target", fs)
	client.SetEndpoints(mockGoogle.URL+"/drive/v3", mockGoogle.URL+"/upload/drive/v3", mockGoogle.URL+"/oauth/token")

	// Seed an access token that appears valid locally but is rejected by Google (401).
	err := client.SaveToken(&OAuthToken{
		AccessToken:  "expired-token-1",
		RefreshToken: "refresh-abc",
		Expiry:       time.Now().Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/stream/vid1", nil)
	req.Header.Set("Range", "bytes=10-19")
	rec := httptest.NewRecorder()

	if err := client.StreamProxy(context.Background(), "file-4k-1", "video/mp4", req, rec); err != nil {
		t.Fatalf("StreamProxy: %v", err)
	}

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "ABCDEFGHIJ" {
		t.Fatalf("expected range slice ABCDEFGHIJ, got %q", rec.Body.String())
	}
	if rec.Header().Get("Content-Range") != fmt.Sprintf("bytes 10-19/%d", len(payload)) {
		t.Fatalf("unexpected Content-Range: %s", rec.Header().Get("Content-Range"))
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("missing Accept-Ranges: bytes")
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 refresh call after 401, got %d", refreshCalls.Load())
	}

	// Verify quota check & 85% warning.
	q, err := client.GetStorageQuota(context.Background())
	if err != nil {
		t.Fatalf("GetStorageQuota: %v", err)
	}
	if !q.Warning || q.UsedPercent < 89.9 {
		t.Fatalf("expected warning at ~90%%, got %+v", q)
	}

	// Verify HEAD returns headers with empty body.
	headReq := httptest.NewRequest(http.MethodHead, "/api/stream/vid1", nil)
	headReq.Header.Set("Range", "bytes=10-19")
	headRec := httptest.NewRecorder()
	if err := client.StreamProxy(context.Background(), "file-4k-1", "video/mp4", headReq, headRec); err != nil {
		t.Fatalf("HEAD StreamProxy: %v", err)
	}
	if headRec.Code != http.StatusPartialContent || strings.TrimSpace(headRec.Body.String()) != "" {
		t.Fatalf("expected 206 empty body on HEAD, got %d %q", headRec.Code, headRec.Body.String())
	}
}

func TestStreamProxyUpstreamErrorReturns502AndResumableUpload(t *testing.T) {
	var uploaded bytes.Buffer
	var sawRootQuery bool
	var uploadCalls atomic.Int32
	var list401Once atomic.Bool

	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/oauth/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-refreshed",
				"expires_in":   3600,
			})
		case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodGet:
			if !list401Once.Swap(true) {
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			q := r.URL.Query().Get("q")
			if strings.Contains(q, `'root' in parents`) && strings.Contains(q, `Back\'s\\Dir`) {
				sawRootQuery = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}})
		case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "folder-backups-1"})
		case r.URL.Path == "/upload/drive/v3/files" && r.URL.Query().Get("uploadType") == "resumable":
			w.Header().Set("Location", "http://"+r.Host+"/resumable-session-1")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/resumable-session-1" && r.Method == http.MethodPut:
			uploadCalls.Add(1)
			chunk, _ := io.ReadAll(r.Body)
			uploaded.Write(chunk)
			cr := r.Header.Get("Content-Range")
			if strings.HasSuffix(cr, "/*") {
				w.WriteHeader(308)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "backup-file-99"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGoogle.Close()

	client := NewClient("cid", "csec", "target", credstore.NewFileStore(filepath.Join(t.TempDir(), "tok.json")))
	client.SetEndpoints(mockGoogle.URL+"/drive/v3", mockGoogle.URL+"/upload/drive/v3", mockGoogle.URL+"/oauth/token")
	_ = client.SaveToken(&OAuthToken{
		AccessToken:  "old-tok",
		RefreshToken: "ref-tok",
		ClientID:     "cid",
		ClientSecret: "csec",
		TokenURI:     mockGoogle.URL + "/oauth/token",
		Expiry:       time.Now().Add(time.Hour),
	})

	// 1. EnsureFolder retries on 401, escapes backslashes & quotes, and pins root parent.
	fid, err := client.EnsureFolder(context.Background(), `Back's\Dir`, "")
	if err != nil || fid != "folder-backups-1" || !sawRootQuery {
		t.Fatalf("EnsureFolder failed: fid=%q sawRoot=%v err=%v", fid, sawRootQuery, err)
	}

	// 2. Resumable upload streams >8MiB in multiple chunks (bypassing Drive's 5MB multipart limit).
	big := bytes.Repeat([]byte("A"), 9*1024*1024+123)
	fileID, written, err := client.UploadResumable(context.Background(), "dump.sql.gz", fid, "application/gzip", bytes.NewReader(big))
	if err != nil {
		t.Fatalf("UploadResumable: %v", err)
	}
	if fileID != "backup-file-99" || written != int64(len(big)) || uploaded.Len() != len(big) || uploadCalls.Load() < 2 {
		t.Fatalf("unexpected resumable result: id=%s written=%d got=%d calls=%d", fileID, written, uploaded.Len(), uploadCalls.Load())
	}

	// 3. ExportColabTokenJSON includes both `token` and `access_token` plus `scopes` array.
	exported, err := ExportColabTokenJSON(&OAuthToken{
		AccessToken:  "abc",
		RefreshToken: "def",
		Scope:        DriveFileScope,
		Expiry:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		ClientID:     "cid",
		ClientSecret: "csec",
		TokenURI:     DefaultOAuthTokenURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(exported, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["token"] != "abc" || parsed["access_token"] != "abc" || parsed["refresh_token"] != "def" {
		t.Fatalf("unexpected exported colab token JSON: %s", string(exported))
	}

	// 4. StreamProxy writes 502 Bad Gateway when upstream is unreachable (never silent 200).
	brokenClient := NewClient("cid", "csec", "target", nil)
	brokenClient.SetEndpoints("http://127.0.0.1:1/drive/v3", "", "")
	_ = brokenClient.SaveToken(&OAuthToken{AccessToken: "tok", Expiry: time.Now().Add(time.Hour)})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/stream/x", nil)
	_ = brokenClient.StreamProxy(context.Background(), "file-1", "video/mp4", req, rec)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream failure, got %d", rec.Code)
	}
}
