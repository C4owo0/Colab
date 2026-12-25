package drive

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/media-vault/backend/internal/credstore"
	"github.com/media-vault/backend/internal/model"
)

const (
	DefaultDriveAPIBase  = "https://www.googleapis.com/drive/v3"
	DefaultUploadAPIBase = "https://www.googleapis.com/upload/drive/v3"
	DefaultOAuthTokenURL = "https://oauth2.googleapis.com/token"
	DefaultOAuthAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	DriveFileScope       = "https://www.googleapis.com/auth/drive.file"
)

// OAuthToken is the persisted OAuth2 token payload shared between Go and Colab.
type OAuthToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	Scope        string    `json:"scope"`
	Expiry       time.Time `json:"expiry"`
	ClientID     string    `json:"client_id,omitempty"`
	ClientSecret string    `json:"client_secret,omitempty"`
	TokenURI     string    `json:"token_uri,omitempty"`
}

// Client handles Google Drive OAuth2 refresh, zero-disk Range proxying, quota checks, and backup uploads.
type Client struct {
	clientID     string
	clientSecret string
	tokenTarget  string
	credStore    credstore.Store

	driveAPIBase  string
	uploadAPIBase string
	tokenURL      string
	authURL       string

	httpClient   *http.Client
	streamClient *http.Client

	mu    sync.Mutex
	token *OAuthToken
}

func NewClient(clientID, clientSecret, tokenTarget string, store credstore.Store) *Client {
	transport := &http.Transport{
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true, // Crucial: never silently decompress Range-streamed bytes!
	}
	return &Client{
		clientID:      clientID,
		clientSecret:  clientSecret,
		tokenTarget:   tokenTarget,
		credStore:     store,
		driveAPIBase:  DefaultDriveAPIBase,
		uploadAPIBase: DefaultUploadAPIBase,
		tokenURL:      DefaultOAuthTokenURL,
		authURL:       DefaultOAuthAuthURL,
		httpClient:    &http.Client{Timeout: 30 * time.Second},
		streamClient:  &http.Client{Transport: transport}, // No total timeout on multi-GB 4K video streams!
	}
}

// SetEndpoints overrides Google endpoints (used in unit tests).
func (c *Client) SetEndpoints(driveBase, uploadBase, tokenURL string) {
	if driveBase != "" {
		c.driveAPIBase = strings.TrimRight(driveBase, "/")
	}
	if uploadBase != "" {
		c.uploadAPIBase = strings.TrimRight(uploadBase, "/")
	}
	if tokenURL != "" {
		c.tokenURL = tokenURL
	}
}

func (c *Client) HasCredentials() bool {
	if c == nil || c.clientID == "" || c.clientSecret == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != nil && (c.token.RefreshToken != "" || c.token.AccessToken != "") {
		return true
	}
	if c.credStore == nil {
		return false
	}
	raw, err := c.credStore.Load(c.tokenTarget)
	if err != nil {
		return false
	}
	var tok OAuthToken
	if err := json.Unmarshal(raw, &tok); err != nil {
		return false
	}
	c.token = &tok
	return tok.RefreshToken != "" || tok.AccessToken != ""
}

// RunInteractiveAuth executes Desktop OAuth2 PKCE flow on loopback 127.0.0.1 and saves to Credential Manager.
func (c *Client) RunInteractiveAuth(ctx context.Context, onAuthURL func(authURL string)) (*OAuthToken, error) {
	if c.clientID == "" || c.clientSecret == "" {
		return nil, errors.New("GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET are required")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen loopback: %w", err)
	}
	defer ln.Close()

	redirectURI := fmt.Sprintf("http://%s/oauth/callback", ln.Addr().String())
	verifier, challenge, err := generatePKCE()
	if err != nil {
		return nil, err
	}
	state, err := randomURLToken(24)
	if err != nil {
		return nil, err
	}

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		if errMsg := r.URL.Query().Get("error"); errMsg != "" {
			errCh <- fmt.Errorf("oauth error: %s", errMsg)
			http.Error(w, "Authorization failed: "+errMsg, http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("state") != state {
			errCh <- errors.New("oauth state mismatch")
			http.Error(w, "Invalid state", http.StatusBadRequest)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			errCh <- errors.New("missing authorization code")
			http.Error(w, "Missing code", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body><h2>Media Vault authorized!</h2><p>You can close this tab and return to the terminal.</p></body></html>")
		codeCh <- code
	})

	srv := &http.Server{Handler: mux}
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	q := url.Values{
		"client_id":             {c.clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {DriveFileScope},
		"access_type":           {"offline"},
		"prompt":                {"consent"},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	authURL := c.authURL + "?" + q.Encode()
	if onAuthURL != nil {
		onAuthURL(authURL)
	}

	var code string
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case e := <-errCh:
		return nil, e
	case code = <-codeCh:
	}

	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {redirectURI},
	}
	tok, err := c.exchangeToken(ctx, form)
	if err != nil {
		return nil, err
	}
	tok.ClientID = c.clientID
	tok.ClientSecret = c.clientSecret
	tok.TokenURI = c.tokenURL

	if err := c.SaveToken(tok); err != nil {
		return nil, err
	}
	return tok, nil
}

func (c *Client) SaveToken(tok *OAuthToken) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = tok
	if c.credStore == nil {
		return nil
	}
	// Compact JSON keeps payload well under Windows Credential Manager's 2560-byte blob limit.
	raw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	return c.credStore.Save(c.tokenTarget, raw)
}

// ExportColabTokenJSON returns a JSON payload compatible with both google.oauth2.credentials
// (`token`, `scopes`) and Go's OAuthToken (`access_token`, `scope`).
func ExportColabTokenJSON(tok *OAuthToken) ([]byte, error) {
	if tok == nil {
		return nil, errors.New("nil token")
	}
	scopes := strings.Fields(tok.Scope)
	if len(scopes) == 0 {
		scopes = []string{DriveFileScope}
	}
	payload := map[string]any{
		"token":         tok.AccessToken,
		"access_token":  tok.AccessToken,
		"refresh_token": tok.RefreshToken,
		"token_type":    tok.TokenType,
		"scope":         strings.Join(scopes, " "),
		"scopes":        scopes,
		"expiry":        tok.Expiry.UTC().Format(time.RFC3339),
		"client_id":     tok.ClientID,
		"client_secret": tok.ClientSecret,
		"token_uri":     tok.TokenURI,
	}
	return json.MarshalIndent(payload, "", "  ")
}

func (c *Client) getAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.token == nil && c.credStore != nil {
		raw, err := c.credStore.Load(c.tokenTarget)
		if err != nil {
			return "", fmt.Errorf("load drive oauth token (%s): %w", c.credStore.BackendName(), err)
		}
		var tok OAuthToken
		if err := json.Unmarshal(raw, &tok); err != nil {
			return "", fmt.Errorf("parse stored oauth token: %w", err)
		}
		c.token = &tok
	}
	if c.token == nil {
		return "", errors.New("google drive token not initialized; run `vault-server auth`")
	}

	if !forceRefresh && c.token.AccessToken != "" && time.Now().Add(90*time.Second).Before(c.token.Expiry) {
		return c.token.AccessToken, nil
	}
	if c.token.RefreshToken == "" {
		if !forceRefresh && c.token.AccessToken != "" {
			return c.token.AccessToken, nil
		}
		return "", errors.New("google drive refresh token missing; re-run `vault-server auth`")
	}

	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"refresh_token": {c.token.RefreshToken},
		"grant_type":    {"refresh_token"},
	}
	refreshed, err := c.exchangeToken(ctx, form)
	if err != nil {
		return "", fmt.Errorf("refresh drive token: %w", err)
	}
	c.token.AccessToken = refreshed.AccessToken
	c.token.Expiry = refreshed.Expiry
	if refreshed.RefreshToken != "" {
		c.token.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.TokenType != "" {
		c.token.TokenType = refreshed.TokenType
	}
	if c.credStore != nil {
		if raw, mErr := json.Marshal(c.token); mErr == nil {
			_ = c.credStore.Save(c.tokenTarget, raw)
		}
	}
	return c.token.AccessToken, nil
}

func (c *Client) exchangeToken(ctx context.Context, form url.Values) (*OAuthToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oauth token endpoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if parsed.AccessToken == "" {
		return nil, errors.New("oauth response missing access_token")
	}
	exp := parsed.ExpiresIn
	if exp <= 0 {
		exp = 3600
	}
	return &OAuthToken{
		AccessToken:  parsed.AccessToken,
		RefreshToken: parsed.RefreshToken,
		TokenType:    parsed.TokenType,
		Scope:        parsed.Scope,
		Expiry:       time.Now().Add(time.Duration(exp) * time.Second),
	}, nil
}

// StreamProxy forwards HTTP Range/HEAD/GET requests directly to Google Drive files.get?alt=media
// without writing any bytes to local disk.
func (c *Client) StreamProxy(ctx context.Context, fileID, fallbackMime string, r *http.Request, w http.ResponseWriter) error {
	if fileID == "" {
		http.Error(w, "missing drive file id", http.StatusNotFound)
		return errors.New("empty drive file id")
	}

	upstreamURL := fmt.Sprintf("%s/files/%s?alt=media&acknowledgeAbuse=true", c.driveAPIBase, url.PathEscape(fileID))

	doUpstream := func(forceRefresh bool) (*http.Response, error) {
		accessToken, err := c.getAccessToken(ctx, forceRefresh)
		if err != nil {
			return nil, err
		}
		method := http.MethodGet
		if r.Method == http.MethodHead {
			method = http.MethodHead
		}
		req, err := http.NewRequestWithContext(ctx, method, upstreamURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		if rng := r.Header.Get("Range"); rng != "" {
			req.Header.Set("Range", rng)
		}
		if ifRange := r.Header.Get("If-Range"); ifRange != "" {
			req.Header.Set("If-Range", ifRange)
		}
		if ifNoneMatch := r.Header.Get("If-None-Match"); ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		return c.streamClient.Do(req)
	}

	resp, err := doUpstream(false)
	if err != nil {
		if ctx.Err() == nil {
			http.Error(w, "upstream drive stream error: "+err.Error(), http.StatusBadGateway)
		}
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		resp, err = doUpstream(true)
		if err != nil {
			if ctx.Err() == nil {
				http.Error(w, "upstream drive auth retry failed: "+err.Error(), http.StatusBadGateway)
			}
			return err
		}
	}
	defer resp.Body.Close()

	// Forward essential streaming headers.
	copyHeaders := []string{
		"Content-Type",
		"Content-Length",
		"Content-Range",
		"ETag",
		"Last-Modified",
	}
	for _, h := range copyHeaders {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if w.Header().Get("Content-Type") == "" && fallbackMime != "" {
		w.Header().Set("Content-Type", fallbackMime)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=300")

	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return nil
	}

	buf := make([]byte, 64*1024)
	_, copyErr := io.CopyBuffer(w, resp.Body, buf)
	return copyErr
}

func (c *Client) doAuthorized(ctx context.Context, client *http.Client, makeReq func(accessToken string) (*http.Request, error)) (*http.Response, error) {
	tok, err := c.getAccessToken(ctx, false)
	if err != nil {
		return nil, err
	}
	req, err := makeReq(tok)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		tok, err = c.getAccessToken(ctx, true)
		if err != nil {
			return nil, err
		}
		req, err = makeReq(tok)
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}
	return resp, nil
}

// GetStorageQuota queries Google Drive storage usage & limit (for P6 quota alerts).
func (c *Client) GetStorageQuota(ctx context.Context) (*model.DriveQuota, error) {
	resp, err := c.doAuthorized(ctx, c.httpClient, func(accessToken string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.driveAPIBase+"/about?fields=storageQuota", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("drive about HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		StorageQuota struct {
			Limit        string `json:"limit"`
			Usage        string `json:"usage"`
			UsageInDrive string `json:"usageInDrive"`
		} `json:"storageQuota"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}

	limit, _ := strconv.ParseInt(parsed.StorageQuota.Limit, 10, 64)
	usage, _ := strconv.ParseInt(parsed.StorageQuota.Usage, 10, 64)
	usageDrive, _ := strconv.ParseInt(parsed.StorageQuota.UsageInDrive, 10, 64)
	var pct float64
	if limit > 0 {
		pct = (float64(usage) / float64(limit)) * 100.0
	}
	return &model.DriveQuota{
		LimitBytes:        limit,
		UsageBytes:        usage,
		UsageInDriveBytes: usageDrive,
		UsedPercent:       pct,
		Warning:           pct >= 85.0,
	}, nil
}

func escapeDriveQuery(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return s
}

// EnsureFolder finds or creates a folder in Google Drive under parentID (defaults to 'root').
func (c *Client) EnsureFolder(ctx context.Context, name, parentID string) (string, error) {
	if parentID == "" {
		parentID = "root"
	}
	escaped := escapeDriveQuery(name)
	q := fmt.Sprintf(
		"mimeType='application/vnd.google-apps.folder' and name='%s' and '%s' in parents and trashed=false",
		escaped, escapeDriveQuery(parentID),
	)
	listURL := c.driveAPIBase + "/files?fields=files(id,name)&q=" + url.QueryEscape(q)
	resp, err := c.doAuthorized(ctx, c.httpClient, func(accessToken string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var listRes struct {
		Files []struct {
			ID string `json:"id"`
		} `json:"files"`
	}
	if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&listRes) == nil && len(listRes.Files) > 0 {
		return listRes.Files[0].ID, nil
	}

	meta := map[string]any{
		"name":     name,
		"mimeType": "application/vnd.google-apps.folder",
		"parents":  []string{parentID},
	}
	metaBytes, _ := json.Marshal(meta)
	createResp, err := c.doAuthorized(ctx, c.httpClient, func(accessToken string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.driveAPIBase+"/files?fields=id", bytes.NewReader(metaBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK && createResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(io.LimitReader(createResp.Body, 4096))
		return "", fmt.Errorf("create folder HTTP %d: %s", createResp.StatusCode, string(b))
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		return "", err
	}
	return created.ID, nil
}

// UploadResumable streams arbitrarily large content (e.g. hundreds of MB of gzipped pg_dump)
// directly to Google Drive via uploadType=resumable in 8 MiB chunks without hitting the 5 MB multipart limit
// and without touching local disk.
func (c *Client) UploadResumable(ctx context.Context, filename, parentID, mimeType string, r io.Reader) (string, int64, error) {
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	meta := map[string]any{"name": filename}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return "", 0, err
	}

	initURL := c.uploadAPIBase + "/files?uploadType=resumable&fields=id"
	initResp, err := c.doAuthorized(ctx, c.httpClient, func(accessToken string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, initURL, bytes.NewReader(metaBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		req.Header.Set("X-Upload-Content-Type", mimeType)
		return req, nil
	})
	if err != nil {
		return "", 0, fmt.Errorf("initiate resumable upload: %w", err)
	}
	defer initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK && initResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(io.LimitReader(initResp.Body, 4096))
		return "", 0, fmt.Errorf("initiate resumable upload HTTP %d: %s", initResp.StatusCode, strings.TrimSpace(string(b)))
	}
	sessionURI := initResp.Header.Get("Location")
	if sessionURI == "" {
		return "", 0, errors.New("resumable upload response missing Location header")
	}

	// Google Drive requires chunk sizes to be multiples of 256 KiB except for the final chunk.
	const chunkSize = 8 * 1024 * 1024
	buf := make([]byte, chunkSize)
	var offset int64

	for {
		n, readErr := io.ReadFull(r, buf)
		eof := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
		if readErr != nil && !eof {
			return "", offset, fmt.Errorf("read upload stream: %w", readErr)
		}

		// Handle 0-byte empty upload cleanly.
		if n == 0 && offset == 0 && eof {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, bytes.NewReader(nil))
			if err != nil {
				return "", 0, err
			}
			req.Header.Set("Content-Range", "bytes */0")
			resp, err := c.streamClient.Do(req)
			if err != nil {
				return "", 0, err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				return "", 0, fmt.Errorf("empty resumable upload HTTP %d: %s", resp.StatusCode, string(b))
			}
			var res struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
				return "", 0, err
			}
			return res.ID, 0, nil
		}

		if n == 0 && eof {
			// Exact multiple of chunkSize finished on previous chunk; finalize total length.
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, bytes.NewReader(nil))
			if err != nil {
				return "", offset, err
			}
			req.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", offset))
			resp, err := c.streamClient.Do(req)
			if err != nil {
				return "", offset, err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				return "", offset, fmt.Errorf("finalize resumable upload HTTP %d: %s", resp.StatusCode, string(b))
			}
			var res struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
				return "", offset, err
			}
			return res.ID, offset, nil
		}

		chunk := buf[:n]
		endByte := offset + int64(n) - 1
		var contentRange string
		if eof {
			contentRange = fmt.Sprintf("bytes %d-%d/%d", offset, endByte, offset+int64(n))
		} else {
			contentRange = fmt.Sprintf("bytes %d-%d/*", offset, endByte)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, bytes.NewReader(chunk))
		if err != nil {
			return "", offset, err
		}
		req.ContentLength = int64(n)
		req.Header.Set("Content-Type", mimeType)
		req.Header.Set("Content-Range", contentRange)

		resp, err := c.streamClient.Do(req)
		if err != nil {
			return "", offset, fmt.Errorf("upload chunk at offset %d: %w", offset, err)
		}
		offset += int64(n)

		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			var res struct {
				ID string `json:"id"`
			}
			decErr := json.NewDecoder(resp.Body).Decode(&res)
			resp.Body.Close()
			if decErr != nil {
				return "", offset, decErr
			}
			return res.ID, offset, nil
		}
		if resp.StatusCode == 308 { // Resume Incomplete
			resp.Body.Close()
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return "", offset, fmt.Errorf("resumable chunk HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
}

// UploadMultipartFile uploads small files (<= 4 MiB) via multipart and automatically upgrades
// larger payloads to UploadResumable so Google Drive's 5 MB multipart limit is never breached.
func (c *Client) UploadMultipartFile(ctx context.Context, filename, parentID, mimeType string, content []byte) (string, error) {
	if len(content) > 4*1024*1024 {
		id, _, err := c.UploadResumable(ctx, filename, parentID, mimeType, bytes.NewReader(content))
		return id, err
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	metaPartHeader := textproto.MIMEHeader{}
	metaPartHeader.Set("Content-Type", "application/json; charset=UTF-8")
	metaPart, err := mw.CreatePart(metaPartHeader)
	if err != nil {
		return "", err
	}
	meta := map[string]any{"name": filename}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	if err := json.NewEncoder(metaPart).Encode(meta); err != nil {
		return "", err
	}

	mediaPartHeader := textproto.MIMEHeader{}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	mediaPartHeader.Set("Content-Type", mimeType)
	mediaPart, err := mw.CreatePart(mediaPartHeader)
	if err != nil {
		return "", err
	}
	if _, err := mediaPart.Write(content); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	bodyBytes := body.Bytes()
	u := c.uploadAPIBase + "/files?uploadType=multipart&fields=id"
	resp, err := c.doAuthorized(ctx, c.streamClient, func(accessToken string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Content-Type", "multipart/related; boundary="+mw.Boundary())
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("upload HTTP %d: %s", resp.StatusCode, string(b))
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", err
	}
	return res.ID, nil
}

func generatePKCE() (verifier, challenge string, err error) {
	verifier, err = randomURLToken(48)
	if err != nil {
		return "", "", err
	}
	h := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(h[:])
	return verifier, challenge, nil
}

func randomURLToken(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
