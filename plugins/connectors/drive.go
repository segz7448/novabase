package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

const driveID = "google-drive"
const driveScope = "https://www.googleapis.com/auth/drive.file"
const googleToken = "https://oauth2.googleapis.com/token"
const driveUpload = "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&fields=id,size,sha256Checksum"
const maxDriveCopyTime = 15 * time.Minute

type driveConfig struct{ ClientID, ClientSecret, Refresh string }
type deviceSession struct {
	owner, code   string
	cfg           driveConfig
	next, expires time.Time
	interval      time.Duration
}
type driveState struct {
	oauth   sync.Mutex
	pending *deviceSession
	upload  sync.Mutex
}

type tokenResponse struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Scope   string `json:"scope"`
	Error   string `json:"error"`
}

func (p *service) googleForm(ctx context.Context, endpoint string, form url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return errProvider
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 500 || res.StatusCode >= 300 && res.StatusCode < 400 {
		return errProvider
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(result) != nil {
		return errProvider
	}
	return nil
}

func (p *service) bindDrive(g *router.RouterGroup[*core.RequestEvent]) {
	g.POST("/"+driveID+"/start", func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "no-store")
		if p.vault.aead == nil {
			return connectorError(e, errKey)
		}
		if err := apis.CheckRateLimit(e, "nb_drive_device_start", core.RateLimitRule{MaxRequests: 6, Duration: 600}); err != nil {
			return err
		}
		var in struct {
			ClientID     string `json:"clientId"`
			ClientSecret string `json:"clientSecret"`
		}
		if e.BindBody(&in) != nil {
			return e.BadRequestError("Enter a Google device OAuth client ID and secret.", nil)
		}
		in.ClientID = strings.TrimSpace(in.ClientID)
		in.ClientSecret = strings.TrimSpace(in.ClientSecret)
		if len(in.ClientID) > 256 || !strings.HasSuffix(in.ClientID, ".apps.googleusercontent.com") || len(in.ClientSecret) > 256 || in.ClientSecret == "" {
			return e.BadRequestError("Enter a valid Google device OAuth client ID and secret.", nil)
		}
		p.drive.oauth.Lock()
		defer p.drive.oauth.Unlock()
		if p.drive.pending != nil && p.drive.pending.owner != e.Auth.Id && time.Now().Before(p.drive.pending.expires) {
			return e.JSON(409, map[string]any{"status": 409, "message": "Another superuser is connecting Drive."})
		}
		var out struct {
			DeviceCode string `json:"device_code"`
			UserCode   string `json:"user_code"`
			Verify     string `json:"verification_url"`
			Expires    int64  `json:"expires_in"`
			Interval   int64  `json:"interval"`
		}
		err := p.googleForm(e.Request.Context(), "https://oauth2.googleapis.com/device/code", url.Values{"client_id": {in.ClientID}, "scope": {driveScope}}, &out)
		verify, parseErr := url.Parse(out.Verify)
		if err != nil || parseErr != nil || verify.Scheme != "https" || verify.Host != "www.google.com" || verify.Path != "/device" || verify.User != nil || out.DeviceCode == "" || out.UserCode == "" || out.Expires < 1 || out.Expires > 3600 || out.Interval > 60 {
			return connectorError(e, errProvider)
		}
		interval := max(out.Interval, 5)
		now := time.Now()
		p.drive.pending = &deviceSession{owner: e.Auth.Id, code: out.DeviceCode, cfg: driveConfig{ClientID: in.ClientID, ClientSecret: in.ClientSecret}, next: now.Add(time.Duration(interval) * time.Second), expires: now.Add(time.Duration(out.Expires) * time.Second), interval: time.Duration(interval) * time.Second}
		return e.JSON(http.StatusOK, map[string]any{"userCode": out.UserCode, "verificationURL": "https://www.google.com/device", "interval": interval, "expiresIn": out.Expires})
	})
	g.POST("/"+driveID+"/poll", func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "no-store")
		p.drive.oauth.Lock()
		defer p.drive.oauth.Unlock()
		pending := p.drive.pending
		if pending == nil || pending.owner != e.Auth.Id {
			return connectorError(e, errNotConfigured)
		}
		now := time.Now()
		if !now.Before(pending.expires) {
			p.drive.pending = nil
			return e.BadRequestError("The Google sign-in code expired. Start again.", nil)
		}
		if now.Before(pending.next) {
			return e.JSON(200, map[string]any{"state": "pending", "interval": int(pending.interval.Seconds())})
		}
		pending.next = now.Add(pending.interval)
		var out tokenResponse
		err := p.googleForm(e.Request.Context(), googleToken, url.Values{"client_id": {pending.cfg.ClientID}, "client_secret": {pending.cfg.ClientSecret}, "device_code": {pending.code}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}, &out)
		if err != nil {
			return connectorError(e, errProvider)
		}
		switch out.Error {
		case "authorization_pending":
			return e.JSON(200, map[string]any{"state": "pending", "interval": int(pending.interval.Seconds())})
		case "slow_down":
			pending.interval += 5 * time.Second
			pending.next = time.Now().Add(pending.interval)
			return e.JSON(200, map[string]any{"state": "pending", "interval": int(pending.interval.Seconds())})
		case "access_denied", "expired_token":
			p.drive.pending = nil
			return e.BadRequestError("Google sign-in was declined or expired. Start again.", nil)
		}
		if out.Error != "" || out.Refresh == "" || out.Access == "" || !slices.Contains(strings.Fields(out.Scope), driveScope) {
			return connectorError(e, errProvider)
		}
		cfg := pending.cfg
		cfg.Refresh = out.Refresh
		if err := p.vault.save(e.App, driveID, cfg); err != nil {
			return connectorError(e, err)
		}
		p.drive.pending = nil
		connectorAudit(e, "update", driveID)
		return e.JSON(200, map[string]any{"state": "connected"})
	})
	g.DELETE("/"+driveID, func(e *core.RequestEvent) error {
		p.drive.oauth.Lock()
		defer p.drive.oauth.Unlock()
		if !p.drive.upload.TryLock() {
			return e.JSON(409, map[string]any{"status": 409, "message": "Wait for the current Drive copy to finish before disconnecting."})
		}
		defer p.drive.upload.Unlock()
		p.drive.pending = nil
		return remove(driveID)(e)
	})
	g.GET("/"+driveID+"/status", func(e *core.RequestEvent) error {
		items := []struct {
			Name  string `db:"name" json:"name"`
			Value string `db:"value" json:"value"`
		}{}
		if err := e.App.ConcurrentDB().NewQuery(`SELECT name,value FROM _nb_connector_runtime WHERE name IN ('drive_copy_status','drive_copy_name','drive_copy_at') ORDER BY name`).All(&items); err != nil {
			return connectorError(e, err)
		}
		return e.JSON(200, map[string]any{"lastCopy": items})
	})
}

func (p *service) backupHook(e *core.BackupEvent) error {
	if err := e.Next(); err != nil {
		return err
	}
	if p.vault.aead == nil {
		return nil
	}
	p.drive.upload.Lock()
	defer p.drive.upload.Unlock()
	var cfg driveConfig
	err := p.vault.read(e.App, driveID, &cfg)
	if errors.Is(err, errNotConfigured) {
		return nil
	}
	backupErr := err
	if backupErr == nil {
		ctx, cancel := context.WithTimeout(e.Context, maxDriveCopyTime)
		defer cancel()
		backupErr = p.copyBackup(ctx, e.App, e.Name, cfg)
	}
	state := "copied"
	if backupErr != nil {
		state = "failed"
		e.App.Logger().Warn("Google Drive copy failed; primary backup was created")
	}
	_, err = e.App.DB().NewQuery(`INSERT INTO _nb_connector_runtime (name,value) VALUES ('drive_copy_status',{:s}),('drive_copy_name',{:n}),('drive_copy_at',CURRENT_TIMESTAMP)
 ON CONFLICT(name) DO UPDATE SET value=excluded.value`).Bind(dbx.Params{"s": state, "n": e.Name}).Execute()
	if err != nil {
		e.App.Logger().Warn("Could not record Google Drive backup copy status")
	}
	return nil
}

func (p *service) copyBackup(ctx context.Context, app core.App, name string, cfg driveConfig) error {
	fs, err := app.NewBackupsFilesystem()
	if err != nil {
		return errProvider
	}
	defer fs.Close()
	fs.SetContext(ctx)
	attrs, err := fs.Attributes(name)
	if err != nil || attrs.Size <= 0 {
		return errProvider
	}
	src, err := fs.GetReader(name)
	if err != nil {
		return errProvider
	}
	defer src.Close()
	var token tokenResponse
	err = p.googleForm(ctx, googleToken, url.Values{"client_id": {cfg.ClientID}, "client_secret": {cfg.ClientSecret}, "refresh_token": {cfg.Refresh}, "grant_type": {"refresh_token"}}, &token)
	if err != nil || token.Error != "" || token.Access == "" {
		return errProvider
	}
	return p.uploadDrive(ctx, name, token.Access, src, attrs.Size)
}

func (p *service) uploadDrive(ctx context.Context, name, token string, src io.Reader, size int64) error {
	meta, _ := json.Marshal(map[string]any{"name": path.Base(name), "mimeType": "application/zip", "appProperties": map[string]string{"source": "novabase-backup"}})
	req, err := http.NewRequestWithContext(ctx, "POST", driveUpload, strings.NewReader(string(meta)))
	if err != nil {
		return errProvider
	}
	req.Header = bearer(token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Upload-Content-Type", "application/zip")
	req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errProvider
	}
	location, err := url.Parse(res.Header.Get("Location"))
	if err != nil || location.Scheme != "https" || location.Host != "www.googleapis.com" || location.Path != "/upload/drive/v3/files" || location.User != nil || location.Fragment != "" || location.Query().Get("upload_id") == "" {
		return errProvider
	}
	hash := sha256.New()
	req, err = http.NewRequestWithContext(ctx, "PUT", location.String(), io.TeeReader(src, hash))
	if err != nil {
		return errProvider
	}
	req.Header = bearer(token)
	req.Header.Set("Content-Type", "application/zip")
	req.ContentLength = size
	req.Header.Set("Content-Range", "bytes 0-"+strconv.FormatInt(size-1, 10)+"/"+strconv.FormatInt(size, 10))
	uploadClient := *p.client
	uploadClient.Timeout = maxDriveCopyTime
	res, err = uploadClient.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	var out struct {
		ID     string `json:"id"`
		Size   string `json:"size"`
		SHA256 string `json:"sha256Checksum"`
	}
	if res.StatusCode != 200 && res.StatusCode != 201 || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&out) != nil || out.ID == "" || out.Size != strconv.FormatInt(size, 10) || !strings.EqualFold(out.SHA256, hex.EncodeToString(hash.Sum(nil))) {
		return errProvider
	}
	return nil
}
