// Package schemaplan compares collection exports without modifying a database.
package schemaplan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

const limit = 4 << 20

var symbol = regexp.MustCompile(`^[A-Za-z0-9_]{1,100}$`)

type object = map[string]any
type change struct {
	Kind       string `json:"kind"`
	Collection string `json:"collection"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Risk       string `json:"risk"`
	Confirmed  bool   `json:"confirmed"`
}
type rename struct {
	Collection string `json:"collectionId"`
	Field      string `json:"fieldId"`
	From       string `json:"from"`
	To         string `json:"to"`
}
type plan struct {
	Baseline  string   `json:"baseline"`
	Changes   []change `json:"changes"`
	Blockers  []string `json:"blockers"`
	Migration string   `json:"migration,omitempty"`
}
type parsed struct {
	all  []object
	byID map[string]object
}

func text(v any) string { out, _ := v.(string); return out }
func read(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if len(b) > limit {
		return nil, errors.New("schema plan input exceeded 4 MiB")
	}
	return b, err
}
func readFile(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("schema file is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return read(f)
}
func normal(raw []byte) (parsed, error) {
	var input []object
	if err := json.Unmarshal(raw, &input); err != nil || input == nil || len(input) > 250 {
		return parsed{}, errors.New("expected a collection export array of at most 250 items")
	}
	out := parsed{all: []object{}, byID: map[string]object{}}
	names := map[string]bool{}
	for _, c := range input {
		n, id := text(c["name"]), text(c["id"])
		if c["system"] == true || strings.HasPrefix(n, "_") {
			continue
		}
		typ := text(c["type"])
		if !symbol.MatchString(n) || !symbol.MatchString(id) || names[strings.ToLower(n)] || out.byID[id] != nil || !slices.Contains([]string{"base", "auth", "view"}, typ) {
			return parsed{}, errors.New("missing or duplicate stable collection ID/name, or invalid type")
		}
		names[strings.ToLower(n)] = true
		for _, k := range []string{"created", "updated", "oauth2", "authToken", "fileToken", "passwordResetToken", "emailChangeToken", "verificationToken"} {
			delete(c, k)
		}
		fields, ok := c["fields"].([]any)
		if !ok || len(fields) > 250 {
			return parsed{}, errors.New("each collection needs a fields array")
		}
		fIDs, fNames := map[string]bool{}, map[string]bool{}
		for _, entry := range fields {
			f, ok := entry.(object)
			if !ok {
				return parsed{}, errors.New("invalid field")
			}
			fname, fid := text(f["name"]), text(f["id"])
			if !symbol.MatchString(fname) || !symbol.MatchString(fid) || fIDs[fid] || fNames[strings.ToLower(fname)] || !symbol.MatchString(text(f["type"])) {
				return parsed{}, errors.New("missing or duplicate stable field ID/name")
			}
			fIDs[fid], fNames[strings.ToLower(fname)] = true, true
		}
		out.all = append(out.all, c)
		out.byID[id] = c
	}
	slices.SortFunc(out.all, func(a, b object) int { return strings.Compare(text(a["id"]), text(b["id"])) })
	return out, nil
}
func canonical(v any) []byte { b, _ := json.Marshal(v); return b }
func equal(a, b any) bool    { return bytes.Equal(canonical(a), canonical(b)) }
func shallow(in object, skip ...string) object {
	out := object{}
	for k, v := range in {
		if !slices.Contains(skip, k) {
			out[k] = v
		}
	}
	return out
}
func fields(c object) map[string]object {
	out := map[string]object{}
	for _, v := range c["fields"].([]any) {
		f := v.(object)
		out[text(f["id"])] = f
	}
	return out
}
func appendChange(p *plan, kind, col, from, to, risk string, confirmed bool) {
	p.Changes = append(p.Changes, change{kind, col, from, to, risk, confirmed})
}
func Build(current, desired []byte, allow []rename) (plan, error) {
	a, err := normal(current)
	if err != nil {
		return plan{}, fmt.Errorf("current: %w", err)
	}
	b, err := normal(desired)
	if err != nil {
		return plan{}, fmt.Errorf("desired: %w", err)
	}
	digest := sha256.Sum256(canonical(a.all))
	p := plan{Baseline: hex.EncodeToString(digest[:]), Changes: []change{}, Blockers: []string{}}
	confirmations := map[string]rename{}
	used := map[string]bool{}
	for _, r := range allow {
		key := r.Collection + ":" + r.Field
		if !symbol.MatchString(r.Collection) || !symbol.MatchString(r.Field) || !symbol.MatchString(r.From) || !symbol.MatchString(r.To) || confirmations[key].Collection != "" {
			return plan{}, errors.New("invalid or duplicate explicit rename confirmation")
		}
		confirmations[key] = r
	}
	block := func(message string) { p.Blockers = append(p.Blockers, message) }
	var patches []object
	for _, old := range a.all {
		id, n := text(old["id"]), text(old["name"])
		next := b.byID[id]
		if next == nil {
			appendChange(&p, "drop_collection", n, n, "", "destructive", false)
			block("Collection removal needs a separately reviewed migration: " + n)
			continue
		}
		if n != text(next["name"]) {
			appendChange(&p, "rename_collection", n, n, text(next["name"]), "review", false)
			block("Collection renames need a separately reviewed migration: " + n)
		}
		if !equal(shallow(old, "name", "fields"), shallow(next, "name", "fields")) {
			for _, key := range []string{"type", "listRule", "viewRule", "createRule", "updateRule", "deleteRule", "manageRule", "authRule", "indexes", "viewQuery"} {
				if !equal(old[key], next[key]) {
					appendChange(&p, "change_"+key, n, "", "", "review", false)
				}
			}
			block("Policy, index, view, type or collection metadata changes need a separately reviewed migration: " + n)
		}
		oldFields, newFields := fields(old), fields(next)
		var renameFields []object
		var addFields []object
		var orderedIDs []string
		for _, raw := range old["fields"].([]any) {
			f := raw.(object)
			fid := text(f["id"])
			orderedIDs = append(orderedIDs, fid)
			nf := newFields[fid]
			fn := text(f["name"])
			if nf == nil {
				appendChange(&p, "drop_field", n, fn, "", "destructive", false)
				block("Field removal may discard data: " + n + "." + fn)
				continue
			}
			if fn != text(nf["name"]) {
				key := id + ":" + fid
				confirm := confirmations[key]
				ok := confirm.From == fn && confirm.To == text(nf["name"])
				if ok {
					used[key] = true
				}
				appendChange(&p, "rename_field", n, fn, text(nf["name"]), "review", ok)
				if !ok {
					block("Confirm the stable-ID rename explicitly: " + n + "." + fn)
				}
				if old["type"] != "base" || f["system"] == true || old["indexes"] != nil && len(canonical(old["indexes"])) > 2 || !noRules(old) {
					block("Rename involves rules, indexes, non-base or system data: " + n + "." + fn)
				}
				renameFields = append(renameFields, object{"id": fid, "from": fn, "to": text(nf["name"]), "before": f, "after": nf})
			}
			if !equal(shallow(f, "name"), shallow(nf, "name")) {
				appendChange(&p, "change_field", n, fn, text(nf["name"]), "review", false)
				block("Field type, visibility, or validation change needs review: " + n + "." + fn)
			}
		}
		for _, raw := range next["fields"].([]any) {
			f := raw.(object)
			id := text(f["id"])
			fn := text(f["name"])
			if oldFields[id] != nil {
				continue
			}
			risk := "additive"
			if f["required"] == true || f["system"] == true || old["type"] != "base" || !simpleType(text(f["type"])) {
				risk = "review"
				block("Field addition needs a separately reviewed migration: " + n + "." + fn)
			}
			appendChange(&p, "add_field", n, "", fn, risk, false)
			addFields = append(addFields, f)
		}
		if len(renameFields)+len(addFields) > 0 {
			patches = append(patches, object{"id": id, "name": n, "renames": renameFields, "adds": addFields, "priorIds": orderedIDs})
		}
	}
	for _, c := range b.all {
		if a.byID[text(c["id"])] != nil {
			continue
		}
		n := text(c["name"])
		appendChange(&p, "add_collection", n, "", n, "additive", false)
		block("Create the new collection through a separately reviewed migration: " + n)
	}
	for key := range confirmations {
		if !used[key] {
			return plan{}, errors.New("explicit rename confirmation does not match this plan")
		}
	}
	if len(p.Blockers) == 0 && len(patches) > 0 {
		p.Migration = migration(patches)
	}
	return p, nil
}
func noRules(c object) bool {
	for _, key := range []string{"listRule", "viewRule", "createRule", "updateRule", "deleteRule"} {
		if val := text(c[key]); val != "" {
			return false
		}
	}
	return true
}
func simpleType(s string) bool {
	return slices.Contains([]string{"text", "number", "bool", "date", "editor", "email", "url", "json"}, s)
}
func migration(patches []object) string {
	return `// Generated NovaBase migration candidate. Rehearse first. Forward-only.
migrate((app) => {
  const plan = ` + string(canonical(patches)) + `;
  for (const part of plan) {
    const c = app.findCollectionByNameOrId(part.id);
    if (c.id !== part.id || c.name !== part.name || c.type !== "base") throw new Error("collection baseline changed");
    if (JSON.stringify(c.fields.map(f => f.id).sort()) !== JSON.stringify([...part.priorIds].sort())) throw new Error("field baseline changed");
    for (const change of part.renames || []) {
      const field = c.fields.find(f => f.id === change.id);
      if (!field || field.name !== change.from || field.type() !== change.before.type || c.fields.some(f => f.name === change.to)) throw new Error("rename baseline changed");
      for (const key of ["required","system","hidden","presentable","min","max","pattern","onlyInt","maxSize","maxSelect","collectionId","cascadeDelete"]) {
        if ((field[key] ?? null) !== (change.before[key] ?? null)) throw new Error("field options changed since review");
      }
      if ((c.indexes || []).length || [c.listRule,c.viewRule,c.createRule,c.updateRule,c.deleteRule].some(x => x)) throw new Error("review dependent rules and indexes before renaming");
      c.fields.add(new Field(change.after));
    }
    for (const added of part.adds || []) {
      if (c.fields.some(f => f.name === added.name || f.id === added.id)) throw new Error("field baseline changed");
      c.fields.add(new Field(added));
    }
    app.save(c);
  }
}, () => { throw new Error("Forward-only; restore a verified backup or write a separately reviewed down migration."); });
`
}

func Register(app core.App, root *cobra.Command) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/schema-plan", func(e *core.RequestEvent) error {
			e.Response.Header().Set("Cache-Control", "no-store")
			var in struct {
				Desired json.RawMessage `json:"desired"`
				Renames []rename        `json:"renames"`
			}
			if e.BindBody(&in) != nil || len(in.Renames) > 500 {
				return e.BadRequestError("Invalid schema plan input.", nil)
			}
			cols, err := e.App.FindAllCollections()
			if err != nil {
				return err
			}
			current, err := json.Marshal(cols)
			if err != nil {
				return err
			}
			p, err := Build(current, in.Desired, in.Renames)
			if err != nil {
				return e.BadRequestError("Could not compare schema: "+err.Error(), nil)
			}
			return e.JSON(200, p)
		}).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(limit))
		return e.Next()
	})
	var source, target, renames string
	cmd := &cobra.Command{Use: "schema-plan", Short: "Compare two collection exports; never change the database", Args: cobra.NoArgs, Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(c *cobra.Command, _ []string) error {
		a, err := readFile(source)
		if err != nil {
			return err
		}
		b, err := readFile(target)
		if err != nil {
			return err
		}
		var allow []rename
		if renames != "" {
			r, err := readFile(renames)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(r, &allow); err != nil || len(allow) > 500 {
				return errors.New("invalid rename confirmation file")
			}
		}
		p, err := Build(a, b, allow)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(c.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(p)
	}}
	cmd.Flags().StringVar(&source, "current", "", "Current live collection export JSON")
	cmd.Flags().StringVar(&target, "desired", "", "Desired collection export JSON from version control")
	cmd.Flags().StringVar(&renames, "renames", "", "JSON array of confirmed stable-ID renames")
	root.AddCommand(cmd)
}
