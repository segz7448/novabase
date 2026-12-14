package prompts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const suiteTable = "_nb_prompt_test_suites"
const runTable = "_nb_prompt_test_runs"
const suiteSize = 512 << 10

var replayHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var testName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)

type schema struct {
	Type       string             `json:"type"`
	Required   []string           `json:"required,omitempty"`
	Properties map[string]*schema `json:"properties,omitempty"`
	Items      *schema            `json:"items,omitempty"`
	Additional *bool              `json:"additionalProperties,omitempty"`
}
type regressionCase struct {
	Name           string                     `json:"name"`
	Vars           map[string]any             `json:"vars,omitempty"`
	RenderEquals   *string                    `json:"renderEquals,omitempty"`
	RenderContains []string                   `json:"renderContains,omitempty"`
	ResponseSchema *schema                    `json:"responseSchema,omitempty"`
	Replay         map[string]json.RawMessage `json:"replay,omitempty"`
}
type suite struct {
	Cases []regressionCase `json:"cases"`
}
type suiteRow struct {
	Name     string `db:"name" json:"name"`
	Revision int    `db:"revision" json:"revision"`
	Body     string `db:"body" json:"-"`
	Hash     string `db:"hash" json:"sha256"`
}
type caseResult struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Failure string `json:"failure,omitempty"`
}
type runResult struct {
	Version int          `json:"version"`
	Passed  bool         `json:"passed"`
	Cases   []caseResult `json:"cases"`
}
type regressionReport struct {
	Name          string     `json:"name"`
	SuiteRevision int        `json:"suiteRevision"`
	SuiteHash     string     `json:"suiteSha256"`
	Passed        bool       `json:"passed"`
	Candidate     runResult  `json:"candidate"`
	Baseline      *runResult `json:"baseline,omitempty"`
}

func readStrict(data []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	d.UseNumber()
	if !json.Valid(data) {
		return errors.New("malformed JSON")
	}
	return d.Decode(target)
}
func scalar(v any) bool {
	switch v.(type) {
	case string, json.Number, float64, bool:
		return true
	}
	return false
}
func validateSchema(s *schema, depth int) bool {
	if s == nil || depth > 10 || len(s.Properties) > 32 || len(s.Required) > 32 {
		return false
	}
	if s.Type != "object" && (s.Properties != nil || s.Required != nil || s.Additional != nil) {
		return false
	}
	if s.Type != "array" && s.Items != nil {
		return false
	}
	switch s.Type {
	case "object", "array", "string", "number", "integer", "boolean", "null":
	default:
		return false
	}
	require := map[string]bool{}
	for _, k := range s.Required {
		if require[k] || s.Properties[k] == nil {
			return false
		}
		require[k] = true
	}
	for k, x := range s.Properties {
		if k == "" || len(k) > 128 || !validateSchema(x, depth+1) {
			return false
		}
	}
	return s.Items == nil || validateSchema(s.Items, depth+1)
}
func matchesSchema(s *schema, v any) bool {
	switch s.Type {
	case "object":
		ob, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for _, k := range s.Required {
			if _, ok := ob[k]; !ok {
				return false
			}
		}
		for k, x := range ob {
			spec, exists := s.Properties[k]
			if exists {
				if !matchesSchema(spec, x) {
					return false
				}
			} else if s.Additional != nil && !*s.Additional {
				return false
			}
		}
		return true
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return false
		}
		if s.Items != nil {
			for _, x := range arr {
				if !matchesSchema(s.Items, x) {
					return false
				}
			}
		}
		return true
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		raw := n.String()
		if len(raw) > 128 {
			return false
		}
		if split := strings.IndexAny(raw, "eE"); split >= 0 {
			exp, err := strconv.Atoi(raw[split+1:])
			if err != nil || exp > 1000 || exp < -1000 {
				return false
			}
		}
		rat, ok := new(big.Rat).SetString(raw)
		return ok && rat.IsInt()
	case "null":
		return v == nil
	}
	return false
}
func validateSuite(s suite) error {
	if len(s.Cases) < 1 || len(s.Cases) > 50 {
		return errors.New("provide one to 50 cases")
	}
	seen := map[string]bool{}
	for _, c := range s.Cases {
		if !testName.MatchString(c.Name) || seen[c.Name] || len(c.Vars) > 32 || len(c.RenderContains) > 12 || len(c.Replay) > 32 {
			return errors.New("invalid or repeated case, too many variables/checks/replays")
		}
		seen[c.Name] = true
		if c.RenderEquals == nil && len(c.RenderContains) == 0 && c.ResponseSchema == nil {
			return errors.New("every case needs at least one assertion")
		}
		if c.RenderEquals != nil && len(*c.RenderEquals) > 200000 {
			return errors.New("render assertion too large")
		}
		for _, s := range c.RenderContains {
			if len(s) == 0 || len(s) > 4000 {
				return errors.New("invalid render substring assertion")
			}
		}
		for k, v := range c.Vars {
			if !testName.MatchString(k) || !scalar(v) || len(fmt.Sprint(v)) > 4000 {
				return errors.New("test variables must be named scalars up to 4 KB")
			}
		}
		if c.ResponseSchema == nil && len(c.Replay) > 0 || c.ResponseSchema != nil && (!validateSchema(c.ResponseSchema, 0) || len(c.Replay) == 0) {
			return errors.New("a replay and a supported response schema must be provided together")
		}
		for k, v := range c.Replay {
			if !replayHash.MatchString(k) || !json.Valid(v) || len(v) > 64000 {
				return errors.New("replay keys must be rendered SHA-256 strings and values valid JSON up to 64 KB")
			}
		}
	}
	return nil
}
func fingerprint(s string) string { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }
func boundedRender(tpl string, defaults, vars map[string]any) (string, error) {
	bytes := len(tpl)
	for _, m := range placeholder.FindAllStringSubmatchIndex(tpl, -1) {
		name := tpl[m[2]:m[3]]
		v, ok := vars[name]
		if !ok {
			v, ok = defaults[name]
		}
		if !ok || !scalar(v) {
			return "", errors.New("missing or non-scalar test variable")
		}
		bytes += len(fmt.Sprint(v)) - (m[1] - m[0])
		if bytes > 512<<10 {
			return "", errors.New("render exceeds 512 KB")
		}
	}
	return Render(tpl, defaults, vars)
}

func evaluate(s suite, r *core.Record) runResult {
	out := runResult{Version: r.GetInt("version"), Passed: true, Cases: make([]caseResult, 0, len(s.Cases))}
	defaults := map[string]any{}
	_ = r.UnmarshalJSONField("defaults", &defaults)
	for _, c := range s.Cases {
		text, err := boundedRender(r.GetString("template"), defaults, c.Vars)
		why := ""
		switch {
		case err != nil:
			why = "render_failed"
		case c.RenderEquals != nil && text != *c.RenderEquals:
			why = "render_mismatch"
		default:
			for _, fragment := range c.RenderContains {
				if !strings.Contains(text, fragment) {
					why = "render_mismatch"
					break
				}
			}
		}
		if why == "" && c.ResponseSchema != nil {
			replay, ok := c.Replay[fingerprint(text)]
			if !ok {
				why = "missing_replay_for_render"
			} else {
				var value any
				if readStrict(replay, &value) != nil || !matchesSchema(c.ResponseSchema, value) {
					why = "response_schema_mismatch"
				}
			}
		}
		out.Passed = out.Passed && why == ""
		out.Cases = append(out.Cases, caseResult{Name: c.Name, Passed: why == "", Failure: why})
	}
	return out
}

func (p *plugin) registerRegression(e *core.ServeEvent) error {
	if _, err := p.app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_prompt_test_suites(name TEXT NOT NULL,revision INTEGER NOT NULL,body TEXT NOT NULL,hash TEXT NOT NULL,PRIMARY KEY(name,revision));
 CREATE TABLE IF NOT EXISTS _nb_prompt_test_runs(seq INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL,report TEXT NOT NULL,created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
 CREATE INDEX IF NOT EXISTS idx_nb_prompt_test_runs_name ON _nb_prompt_test_runs(name,seq DESC)`).Execute(); err != nil {
		return err
	}
	g := e.Router.Group("/api/novabase/prompt-regressions/{name}").Bind(apis.RequireSuperuserAuth())
	g.GET("/suites", p.suites)
	g.GET("/suites/{revision}", p.readSuite)
	g.POST("/suites", p.saveSuite).Bind(apis.BodyLimit(suiteSize))
	g.POST("/run", p.runSuite).Bind(apis.BodyLimit(4096))
	g.GET("/runs", p.recentRuns)
	return nil
}
func (p *plugin) suites(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows := []suiteRow{}
	err := p.app.DB().NewQuery("SELECT name,revision,hash FROM " + suiteTable + " WHERE name={:n} ORDER BY revision DESC LIMIT 30").Bind(dbx.Params{"n": e.Request.PathValue("name")}).All(&rows)
	if err != nil {
		return e.InternalServerError("Could not list suites.", nil)
	}
	return e.JSON(200, map[string]any{"suites": rows})
}
func (p *plugin) readSuite(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rev, err := strconv.Atoi(e.Request.PathValue("revision"))
	if err != nil || rev < 1 {
		return e.NotFoundError("Unknown suite revision.", nil)
	}
	var row suiteRow
	if err := p.app.DB().NewQuery("SELECT name,revision,body,hash FROM " + suiteTable + " WHERE name={:n} AND revision={:r}").Bind(dbx.Params{"n": e.Request.PathValue("name"), "r": rev}).One(&row); err != nil {
		return e.NotFoundError("Unknown suite revision.", nil)
	}
	return e.JSON(200, map[string]any{"name": row.Name, "revision": row.Revision, "sha256": row.Hash, "suite": json.RawMessage(row.Body)})
}

func (p *plugin) saveSuite(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	name := e.Request.PathValue("name")
	if !testName.MatchString(name) {
		return e.BadRequestError("Invalid prompt name.", nil)
	}
	if _, err := p.find(name, 0); err != nil {
		return e.NotFoundError("Unknown prompt.", nil)
	}
	var raw json.RawMessage
	var body suite
	if err := e.BindBody(&raw); err != nil || len(raw) > suiteSize || readStrict(raw, &body) != nil {
		return e.BadRequestError("Invalid suite JSON or unsupported schema keyword.", nil)
	}
	if err := validateSuite(body); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	compiled, err := json.Marshal(body)
	if err != nil {
		return e.BadRequestError("Invalid suite.", nil)
	}
	row := suiteRow{Name: name, Hash: fingerprint(string(compiled))}
	err = p.app.RunInTransaction(func(tx core.App) error {
		if err := tx.DB().NewQuery("SELECT COALESCE(MAX(revision),0)+1 FROM " + suiteTable + " WHERE name={:n}").Bind(dbx.Params{"n": name}).Row(&row.Revision); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery("INSERT INTO " + suiteTable + "(name,revision,body,hash) VALUES({:n},{:r},{:b},{:h})").Bind(dbx.Params{"n": name, "r": row.Revision, "b": string(compiled), "h": row.Hash}).Execute()
		return err
	})
	if err != nil {
		return e.InternalServerError("Could not save suite.", nil)
	}
	return e.JSON(201, row)
}
func (p *plugin) runSuite(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	name := e.Request.PathValue("name")
	var in struct {
		Suite     int `json:"suiteRevision"`
		Candidate int `json:"candidate"`
		Baseline  int `json:"baseline"`
	}
	if e.BindBody(&in) != nil || in.Suite < 1 || in.Candidate < 1 || in.Baseline < 0 || in.Baseline == in.Candidate {
		return e.BadRequestError("Pin a suite revision and candidate version; optional baseline must be a different version.", nil)
	}
	var row suiteRow
	err := p.app.DB().NewQuery("SELECT name,revision,body,hash FROM " + suiteTable + " WHERE name={:n} AND revision={:r}").Bind(dbx.Params{"n": name, "r": in.Suite}).One(&row)
	if err != nil {
		return e.NotFoundError("Unknown suite revision.", nil)
	}
	var input suite
	if readStrict([]byte(row.Body), &input) != nil || validateSuite(input) != nil {
		return e.InternalServerError("Stored suite data is invalid.", nil)
	}
	candidate, err := p.find(name, in.Candidate)
	if err != nil {
		return e.NotFoundError("Unknown candidate version.", nil)
	}
	result := regressionReport{Name: name, SuiteRevision: row.Revision, SuiteHash: row.Hash, Candidate: evaluate(input, candidate)}
	result.Passed = result.Candidate.Passed
	if in.Baseline > 0 {
		record, err := p.find(name, in.Baseline)
		if err != nil {
			return e.NotFoundError("Unknown baseline version.", nil)
		}
		baseline := evaluate(input, record)
		result.Baseline = &baseline
	}
	data, err := json.Marshal(result)
	if err != nil {
		return e.InternalServerError("Could not encode test report.", nil)
	}
	err = p.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("INSERT INTO " + runTable + "(name,report) VALUES({:n},{:r})").Bind(dbx.Params{"n": name, "r": string(data)}).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery("DELETE FROM " + runTable + " WHERE seq IN(SELECT seq FROM " + runTable + " WHERE name={:n} ORDER BY seq DESC LIMIT -1 OFFSET 100)").Bind(dbx.Params{"n": name}).Execute()
		return err
	})
	if err != nil {
		return e.InternalServerError("Could not save test report.", nil)
	}
	return e.JSON(200, result)
}
func (p *plugin) recentRuns(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows := []struct {
		ID      int64  `db:"seq"`
		Report  string `db:"report"`
		Created string `db:"created"`
	}{}
	if err := p.app.DB().NewQuery("SELECT seq,report,created FROM " + runTable + " WHERE name={:n} ORDER BY seq DESC LIMIT 20").Bind(dbx.Params{"n": e.Request.PathValue("name")}).All(&rows); err != nil {
		return e.InternalServerError("Could not read test reports.", nil)
	}
	out := []map[string]any{}
	for _, r := range rows {
		out = append(out, map[string]any{"id": r.ID, "created": r.Created, "report": json.RawMessage(r.Report)})
	}
	return e.JSON(200, map[string]any{"runs": out})
}
