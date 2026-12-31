package recovery

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const healthRecoveryPath = "/api/novabase/recovery/status"
const screenPath = "/_/recovery"

func repairActions(r inspection) []string {
	actions := []string{"Create and verify a private rescue snapshot before changing the database."}
	if r.settingsFault {
		if r.settingsWillReset {
			actions = append(actions, "Create a new settings key, restore safe defaults, and keep the unreadable settings in the snapshot.")
			actions = append(actions, "After restarting, review mail, local or object storage, backups, trusted proxies, and superuser network restrictions.")
		} else {
			actions = append(actions, "Create a new settings key and reseal the readable settings without changing their contents.")
		}
	}
	if r.auditFault {
		if r.auditKey == "" {
			actions = append(actions, "Create a fresh audit signing key without changing any application field keys.")
		}
		actions = append(actions, fmt.Sprintf("Quarantine %d unreadable audit %s with original IDs and hashes. Keep all %d prior chain entries in the snapshot and start a signed chain linked to the report.", r.unreadable, plural(r.unreadable, "value", "values"), r.auditRows))
	}

	return append(actions, "Leave application collections, records, superusers, and uploaded files unchanged. Restart only after the changes are reported.")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

type recoveryPage struct {
	service      *ownerService
	initial      inspection
	mu           sync.Mutex
	ticket       string
	proof        ownerProof
	until        time.Time
	attempts     int
	window       time.Time
	busy         bool
	result       *repairResult
	restart      chan struct{}
	restartHash  string
	restartUntil time.Time
}

func newRecoveryPage(s *ownerService, r inspection) http.Handler {
	return &recoveryPage{service: s, initial: r, restart: make(chan struct{})}
}

func (h *recoveryPage) RecoveryRestartSignal() <-chan struct{} { return h.restart }

type pageData struct {
	Version, Fault, Storage, Error, Ticket, RestartTicket, LastTested string
	Collections, Records, Superusers, Unreadable                      int
	HasProof, CanRepair, ShowCounts, Snapshot                         bool
	Actions                                                           []string
	Result                                                            *repairResult
	SnapshotName                                                      string
}

func safeProofTransport(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	host = strings.Trim(host, "[]")
	if !net.ParseIP(remote).IsLoopback() || !(net.ParseIP(host).IsLoopback() || host == "localhost") {
		return false
	}
	return r.Header.Get("Forwarded") == "" && r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Forwarded-Host") == "" && r.Header.Get("X-Forwarded-Proto") == ""
}

func sameOrigin(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return u.Scheme == scheme && u.Host == r.Host && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}

func (h *recoveryPage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Frame-Options", "DENY")
	hdr.Set("Referrer-Policy", "same-origin")
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	h.mu.Lock()
	// Take only a snapshot of public state; a long repair never blocks status.
	completed := h.result
	h.mu.Unlock()
	result := h.initial
	if r.URL.Path == "/api/health" || r.URL.Path == healthRecoveryPath {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		hdr.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		ready := hasSnapshot(h.service.root)
		state := "recovery_needed"
		if completed != nil {
			state = "restart_required"
		}
		_ = json.NewEncoder(w).Encode(struct {
			State       string `json:"state"`
			Reason      string `json:"reason"`
			Snapshot    bool   `json:"snapshotAvailable"`
			RecoveryURL string `json:"recoveryUrl"`
		}{state, result.fault, ready, screenPath})
		return
	}
	if r.URL.Path == "/" || r.URL.Path == "/_/" {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		http.Redirect(w, r, screenPath, http.StatusSeeOther)
		return
	}
	if r.URL.Path != screenPath {
		http.NotFound(w, r)
		return
	}
	view := pageData{Version: h.service.version, Fault: result.fault, Storage: result.storage, HasProof: result.recoveryConfigured,
		CanRepair: result.repairable && result.recoveryConfigured && safeProofTransport(r) && completed == nil,
		Snapshot:  hasSnapshot(h.service.root), Actions: repairActions(result)}
	if completed != nil {
		view.Fault = "Repair completed. An owner restart is required."
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		if !(view.CanRepair || completed != nil) || !safeProofTransport(r) || !sameOrigin(r) {
			http.Error(w, "Owner proof requires a direct HTTPS or local connection and a same-origin request.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseMultipartForm(16 << 10); err != nil {
			http.Error(w, "Could not read the recovery form.", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		switch r.PostForm.Get("action") {
		case "restart":
			h.mu.Lock()
			good := h.result != nil && h.restartHash != "" && time.Now().Before(h.restartUntil) && subtle.ConstantTimeCompare([]byte(h.restartHash), []byte(sumText([]byte(r.PostForm.Get("ticket"))))) == 1
			if good {
				h.restartHash = ""
				close(h.restart)
			}
			h.mu.Unlock()
			if !good {
				http.Error(w, "The restart authorization expired. Restart locally or through your deployment controls.", http.StatusForbidden)
				return
			}
			hdr.Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html lang="en"><meta charset="utf-8"><title>NovaBase restarting</title><main><h1>Restarting NovaBase</h1><p><a href="/_/">Open NovaBase Studio</a> when health checks pass.</p></main></html>`)
			return
		case "preview":
			proof := ownerProof{Code: strings.TrimSpace(r.PostForm.Get("code"))}
			if file, _, err := r.FormFile("proof"); err == nil {
				proof.Signed, err = io.ReadAll(io.LimitReader(file, proofMax+1))
				_ = file.Close()
				if err != nil {
					http.Error(w, "Could not read the recovery proof file.", http.StatusBadRequest)
					return
				}
			}
			h.mu.Lock()
			if time.Since(h.window) > time.Minute {
				h.window = time.Now()
				h.attempts = 0
			}
			if h.attempts >= 10 || h.busy || h.result != nil {
				h.mu.Unlock()
				http.Error(w, "Wait a minute before retrying.", http.StatusTooManyRequests)
				return
			}
			if _, err := proof.verify(result.state, result.plan, time.Now()); err != nil {
				h.attempts++
				view.Error = errProof.Error()
				status = http.StatusForbidden
			} else {
				view.Ticket = randomProof()
				h.ticket = sumText([]byte(view.Ticket))
				h.proof = proof
				h.until = time.Now().Add(5 * time.Minute)
				view.ShowCounts = true
			}
			h.mu.Unlock()
		case "repair":
			h.mu.Lock()
			if h.ticket == "" || subtle.ConstantTimeCompare([]byte(h.ticket), []byte(sumText([]byte(r.PostForm.Get("ticket"))))) != 1 || time.Now().After(h.until) || h.busy || h.result != nil {
				h.mu.Unlock()
				http.Error(w, "The confirmation expired. Present owner proof and review the plan again.", http.StatusForbidden)
				return
			}
			proof := h.proof
			h.ticket = ""
			h.proof = ownerProof{}
			h.busy = true
			h.mu.Unlock()
			changes, err := h.service.repair(r.Context(), proof, result.plan)
			h.mu.Lock()
			h.busy = false
			if err == nil {
				h.result = &changes
				view.RestartTicket = randomProof()
				h.restartHash = sumText([]byte(view.RestartTicket))
				h.restartUntil = time.Now().Add(10 * time.Minute)
			}
			h.mu.Unlock()
			if err != nil {
				view.Error = err.Error()
				status = http.StatusConflict
			} else {
				view.Result = &changes
				view.SnapshotName = filepath.Base(changes.Snapshot)
				view.CanRepair = false
				view.ShowCounts = true
				view.Fault = "Repair completed. An owner restart is required."
			}
		default:
			http.Error(w, "Unknown recovery action.", http.StatusBadRequest)
			return
		}
	}
	if view.ShowCounts {
		view.Collections, view.Records, view.Superusers, view.Unreadable = result.collections, result.records, result.admins, result.unreadable
		view.LastTested = result.state.tested
		if view.LastTested == "" {
			view.LastTested = "Not tested yet"
		}
	}
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = ownerTemplate.Execute(w, view)
	}
}

var ownerTemplate = template.Must(template.New("recovery").Funcs(template.FuncMap{"plural": plural}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>NovaBase | Owner recovery</title>
<style>
:root{color-scheme:dark;font:16px system-ui,sans-serif;background:#111521;color:#e5edfb}body{margin:0}main{max-width:720px;margin:0 auto;padding:38px 20px 55px}header{border-bottom:1px solid #354055;padding:0 0 16px;margin:0 0 25px;color:#b9c8df;font-weight:700;letter-spacing:.05em}.brand{color:#9ac5ff}h1{font-size:2rem;line-height:1.15;margin:0 0 .6em}h2{font-size:1.18rem;margin-top:0}.fault{background:#2c221e;color:#ffdaa6;border:1px solid #765337;padding:14px 16px;border-radius:8px;font-weight:600}.card{border:1px solid #354055;border-radius:10px;background:#192132;padding:17px 20px;margin:16px 0}dl{display:grid;grid-template-columns:minmax(120px,1fr) 3fr;gap:7px 12px}dt{color:#b9c8df}dd{margin:0;overflow-wrap:anywhere}p,li{line-height:1.5}label{display:block;margin:12px 0 5px}input{display:block;max-width:100%;box-sizing:border-box}input[type=checkbox]{display:inline-block;margin-right:8px}input[type=password]{padding:8px;border:1px solid #52617a;border-radius:4px;width:100%;max-width:320px}button{margin-top:14px;border:0;border-radius:6px;background:#9ac5ff;color:#101927;padding:10px 14px;font-size:1rem;font-weight:700;cursor:pointer}button:focus,input:focus{outline:2px solid #fff;outline-offset:2px}.error{color:#ffb9a9}.quiet{color:#b9c8df}.good{color:#a4efc1}ol{padding-left:20px}code{overflow-wrap:anywhere}
</style></head><body><main><header><span class="brand">NovaBase</span> / Owner tools</header><h1>Owner recovery</h1><p class="fault" role="status">{{.Fault}}</p>
<section class="card"><h2>Deployment status</h2><dl><dt>Database</dt><dd>data.db</dd><dt>NovaBase version</dt><dd>{{.Version}}</dd><dt>Collections</dt><dd>{{if .ShowCounts}}{{.Collections}}{{else}}Available after owner proof{{end}}</dd><dt>Records</dt><dd>{{if .ShowCounts}}{{.Records}}{{else}}Available after owner proof{{end}}</dd><dt>Superusers</dt><dd>{{if .ShowCounts}}{{.Superusers}}{{else}}Available after owner proof{{end}}</dd><dt>Storage</dt><dd>{{.Storage}}</dd><dt>Rescue snapshot</dt><dd>{{if .Snapshot}}Available{{else if .Result}}Available{{else}}None found{{end}}</dd><dt>Recovery kit</dt><dd>{{if .HasProof}}Configured{{else}}Not configured{{end}}</dd>{{if .ShowCounts}}<dt>Last kit test</dt><dd>{{.LastTested}}</dd>{{end}}</dl><p class="quiet">Records, sign-in, normal API traffic, and Studio are unavailable in recovery mode. NovaBase does not disclose records or settings here.</p></section>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
{{if .Result}}<section class="card"><h2 class="good">Repair complete</h2><p>Rescue snapshot <code>{{.SnapshotName}}</code> is available. Collections, application records, and superusers were unchanged.</p>{{if .Result.SettingsReset}}<p>Settings were reset and resealed. Review mail, storage, backups, trusted proxies, and superuser network restrictions.</p>{{else if .Result.SettingsResealed}}<p>Readable settings were preserved and resealed.</p>{{end}}{{if .Result.Retired}}<p>{{.Result.Quarantined}} unreadable audit {{plural .Result.Quarantined "value was" "values were"}} quarantined. {{.Result.Retired}} historical entries were preserved in the snapshot. The new audit chain is linked to the quarantine report.</p>{{end}}<p>Restart to return to normal mode, then run <code>novabase health</code>. You can also restart through your deployment controls.</p>{{if .RestartTicket}}<form method="post" enctype="multipart/form-data"><input type="hidden" name="action" value="restart"><input type="hidden" name="ticket" value="{{.RestartTicket}}"><button>Restart NovaBase</button></form>{{end}}</section>
{{else if .CanRepair}}
{{if .Ticket}}<section class="card"><h2>Review the repair</h2><ol>{{range .Actions}}<li>{{.}}</li>{{end}}</ol><form method="post" enctype="multipart/form-data"><input type="hidden" name="action" value="repair"><input type="hidden" name="ticket" value="{{.Ticket}}"><label><input type="checkbox" required> I reviewed these changes and want to apply them.</label><button>Confirm repair</button></form></section>
{{else}}<section class="card"><h2>Prove you are the owner</h2><p>Enter your recovery code or select your signed recovery file. This checks proof only. You will see the repair plan before approving changes.</p><form method="post" enctype="multipart/form-data" autocomplete="off"><input type="hidden" name="action" value="preview"><label for="code">Recovery code</label><input id="code" type="password" name="code" maxlength="128" autocapitalize="off" spellcheck="false"><label for="proof">Or signed recovery file / AGT approval</label><input id="proof" type="file" name="proof" accept=".json,application/json"><button>Review repair</button></form></section>{{end}}
{{else}}<section class="card"><h2>Next step</h2><p>Use the local <code>novabase recovery</code> command for instructions. If the original keys are available, restore them before attempting a reset. If the database did not pass its checks, restore a verified backup.</p></section>{{end}}
</main></body></html>`))
