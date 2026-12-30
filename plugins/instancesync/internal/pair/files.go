package pair

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/fingerprint"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
	"github.com/segz7448/novabase/tools/filesystem"
)

const maxFile = 8 << 20
const maxFileWindow = 10 << 20

var recordIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
var filenamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,149}$`)

type Attachment struct {
	Collection string `json:"collection"`
	Record     string `json:"record"`
	Name       string `json:"name"`
	Digest     string `json:"digest"`
	Bytes      []byte `json:"bytes"`
}
type fileKey struct{ collection, record, name string }

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (p Pair) activeFiles(tx core.App, items []records.Record) (map[fileKey]string, error) {
	keys := map[fileKey]string{}
	for _, r := range items {
		if !recordIDPattern.MatchString(r.ID) {
			return nil, errors.New("invalid replication record ID")
		}
		col, err := tx.FindCollectionByNameOrId(r.Collection)
		if err != nil {
			return nil, err
		}
		path := col.BaseFilesPath() + "/" + r.ID + "/"
		for name, f := range r.Fields {
			if !p.Scope[r.Collection].Fields[name] {
				return nil, errors.New("attachment field not selected")
			}
			schema, ok := col.Fields.GetByName(name).(*core.FileField)
			if !ok {
				continue
			}
			for _, edit := range f.Live {
				if edit == nil {
					continue
				}
				files, err := fileNames(schema, edit.Value)
				if err != nil {
					return nil, err
				}
				for _, name := range files {
					keys[fileKey{r.Collection, r.ID, name}] = path + name
				}
			}
		}
	}
	return keys, nil
}

func fileNames(field *core.FileField, value json.RawMessage) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	var stored string
	if err := json.Unmarshal(value, &stored); err != nil {
		return nil, err
	}
	var names []string
	if field.IsMultiple() {
		if err := json.Unmarshal([]byte(stored), &names); err != nil {
			return nil, err
		}
	} else if stored != "" {
		names = []string{stored}
	}
	if len(names) > field.MaxSelect && len(names) > 1 {
		return nil, errors.New("too many replicated attachment names")
	}
	for _, n := range names {
		if !filenamePattern.MatchString(n) {
			return nil, errors.New("invalid attachment filename")
		}
	}
	return names, nil
}

func (p Pair) stageAttachments(ctx context.Context, tx core.App, items []records.Record, baseline bool) ([]Attachment, error) {
	keys, err := p.activeFiles(tx, items)
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	if tx.Settings().S3.Enabled {
		return nil, errors.New("file replication currently requires independent local storage")
	}
	var fs *filesystem.System
	if baseline {
		fs, err = tx.NewFilesystem()
		if err != nil {
			return nil, err
		}
		defer fs.Close()
		fs.SetContext(ctx)
	}
	var out []Attachment
	total := 0
	for key, location := range keys {
		a, err := loadFile(tx, key)
		if baseline && errors.Is(err, sql.ErrNoRows) {
			data, err := readAttachment(fs, location)
			if err != nil {
				return nil, err
			}
			a = Attachment{key.collection, key.record, key.name, digest(data), data}
			if err := storeFile(tx, a); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		total += len(a.Bytes)
		if total > maxFileWindow {
			return nil, errors.New("attachment window exceeds replication byte budget")
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Collection != b.Collection {
			return a.Collection < b.Collection
		}
		if a.Record != b.Record {
			return a.Record < b.Record
		}
		return a.Name < b.Name
	})
	return out, nil
}

func (p Pair) ingestAttachments(tx core.App, w Window) error {
	keys, err := p.activeFiles(tx, w.Records)
	if err != nil {
		return err
	}
	if len(keys) != len(w.Attachments) {
		return errors.New("attachment manifest does not match replicated rows")
	}
	if len(keys) != 0 && tx.Settings().S3.Enabled {
		return errors.New("file replication currently requires independent local storage")
	}
	total := 0
	for _, a := range w.Attachments {
		key := fileKey{a.Collection, a.Record, a.Name}
		if _, ok := keys[key]; !ok {
			return errors.New("unexpected or duplicate replicated attachment")
		}
		total += len(a.Bytes)
		if total > maxFileWindow {
			return errors.New("attachment window exceeds replication byte budget")
		}
		if err := storeFile(tx, a); err != nil {
			return err
		}
		delete(keys, key)
	}
	return nil
}

func loadFile(tx core.App, key fileKey) (Attachment, error) {
	a := Attachment{Collection: key.collection, Record: key.record, Name: key.name}
	err := tx.DB().NewQuery(`SELECT digest, data FROM _nb_instance_files WHERE collection={:c} AND record={:r} AND name={:n}`).Bind(dbx.Params{"c": key.collection, "r": key.record, "n": key.name}).Row(&a.Digest, &a.Bytes)
	return a, err
}

func storeFile(tx core.App, a Attachment) error {
	if len(a.Bytes) == 0 || len(a.Bytes) > maxFile || a.Digest != digest(a.Bytes) {
		return errors.New("replication attachment failed digest or size check")
	}
	prev, err := loadFile(tx, fileKey{a.Collection, a.Record, a.Name})
	if err == nil {
		if prev.Digest != a.Digest || !bytes.Equal(prev.Bytes, a.Bytes) {
			return errors.New("replication attachment name has different bytes")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.DB().NewQuery(`INSERT INTO _nb_instance_files(collection,record,name,digest,data) VALUES ({:c},{:r},{:n},{:d},{:b})`).Bind(dbx.Params{"c": a.Collection, "r": a.Record, "n": a.Name, "d": a.Digest, "b": a.Bytes}).Execute()
	return err
}

func toFiles(tx core.App, r *core.Record, f *core.FileField, raw json.RawMessage) ([]any, error) {
	names, err := fileNames(f, raw)
	if err != nil {
		return nil, err
	}
	existing := map[string]bool{}
	if !r.IsNew() {
		for _, n := range r.GetStringSlice(f.Name) {
			existing[n] = true
		}
	}
	values := make([]any, 0, len(names))
	for _, name := range names {
		if existing[name] {
			values = append(values, name)
			continue
		}
		a, err := loadFile(tx, fileKey{r.Collection().Id, r.Id, name})
		if err != nil {
			return nil, err
		}
		if a.Digest != digest(a.Bytes) {
			return nil, errors.New("stored replication attachment failed digest check")
		}
		file := &filesystem.File{Name: name, OriginalName: name, Size: int64(len(a.Bytes)), Reader: &filesystem.BytesReader{Bytes: a.Bytes}}
		values = append(values, file)
	}
	return values, nil
}

// A normal fingerprint reads live local storage. Baseline enrollment instead
// hashes the exact validated bytes inserted into its transactional archive.
func bindFileProof(ctx context.Context, app core.App, scope []fingerprint.Scope, archived map[fileKey]string) (func(), error) {
	var fs *filesystem.System
	closeFS := func() {
		if fs != nil {
			_ = fs.Close()
		}
	}
	for i := range scope {
		c, err := app.FindCollectionByNameOrId(scope[i].Table)
		if err != nil {
			closeFS()
			return nil, err
		}
		fields := map[string]*core.FileField{}
		for _, col := range scope[i].Columns {
			if f, ok := c.Fields.GetByName(col).(*core.FileField); ok {
				fields[col] = f
			}
		}
		if len(fields) == 0 {
			continue
		}
		if archived == nil && fs == nil {
			fs, err = app.NewFilesystem()
			if err != nil {
				return nil, err
			}
			fs.SetContext(ctx)
		}
		scope[i].Supplement = func(id string, columns []string, values []any) ([]byte, error) {
			if !recordIDPattern.MatchString(id) {
				return nil, errors.New("invalid attachment record ID")
			}
			var hashes []string
			for j, name := range columns {
				f := fields[name]
				if f == nil {
					continue
				}
				stored, ok := values[j].(string)
				if !ok {
					return nil, errors.New("invalid attachment storage value")
				}
				raw, _ := json.Marshal(stored)
				names, err := fileNames(f, raw)
				if err != nil {
					return nil, err
				}
				for _, file := range names {
					var hash string
					if archived != nil {
						hash = archived[fileKey{c.Id, id, file}]
						if hash == "" {
							return nil, errors.New("missing staged baseline attachment")
						}
					} else {
						data, err := readAttachment(fs, c.BaseFilesPath()+"/"+id+"/"+file)
						if err != nil {
							return nil, err
						}
						hash = digest(data)
					}
					hashes = append(hashes, hash)
				}
			}
			return json.Marshal(hashes)
		}
	}
	return closeFS, nil
}

func readAttachment(fs *filesystem.System, location string) ([]byte, error) {
	reader, err := fs.GetReader(location)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxFile+1))
	if err = errors.Join(err, reader.Close()); err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxFile {
		return nil, errors.New("unsupported attachment size")
	}
	return data, nil
}

// ArchiveUploads runs after model validation but before core opens storage.
// The archive, CDC row and app record share one commit. This preserves bytes
// even if a subsequent model edit or delete removes the object before staging.
func ArchiveUploads(tx core.App, rec *core.Record, names []string) error {
	var total int
	for _, name := range names {
		field, ok := rec.Collection().Fields.GetByName(name).(*core.FileField)
		if !ok {
			continue
		}
		files, _ := rec.Get(field.Name + ":unsaved").([]*filesystem.File)
		for _, file := range files {
			if !tx.IsTransactional() || tx.Settings().S3.Enabled || !recordIDPattern.MatchString(rec.Id) || !filenamePattern.MatchString(file.Name) {
				return errors.New("attachment outside local transactional replication scope")
			}
			if file.Size <= 0 || file.Size > maxFile {
				return errors.New("attachment exceeds replication size limit")
			}
			src, err := file.Reader.Open()
			if err != nil {
				return err
			}
			data, err := io.ReadAll(io.LimitReader(src, maxFile+1))
			if err = errors.Join(err, src.Close()); err != nil {
				return err
			}
			total += len(data)
			if total > maxFileWindow || int64(len(data)) != file.Size {
				return errors.New("attachment size changed or exceeds replication budget")
			}
			a := Attachment{rec.Collection().Id, rec.Id, file.Name, digest(data), data}
			if err := storeFile(tx, a); err != nil {
				return err
			}
			// Freeze the validated input so the live file cannot differ from the bytes
			// committed to the replication archive if a request temp file changes.
			file.Reader = &filesystem.BytesReader{Bytes: data}
		}
	}
	return nil
}

// pruneAttachments drops superseded attachment copies only after staging all
// local CDC through the locked head and applying the resulting causal state.
// An outbox window already owns its wire payload. Keep all names still live in
// the causal registers, including concurrent alternatives and tombstones.
// This never changes the app's ordinary storage objects.
func (p Pair) pruneAttachments(tx core.App, items []records.Record) error {
	fileCollections := map[string]bool{}
	for _, item := range items {
		enabled, found := fileCollections[item.Collection]
		if !found {
			col, err := tx.FindCachedCollectionByNameOrId(item.Collection)
			if err != nil {
				return err
			}
			for field := range p.Scope[item.Collection].Fields {
				if _, ok := col.Fields.GetByName(field).(*core.FileField); ok {
					enabled = true
					break
				}
			}
			fileCollections[item.Collection] = enabled
		}
		if !enabled {
			continue
		}
		keys, err := p.activeFiles(tx, []records.Record{item})
		if err != nil {
			return err
		}
		keep := make([]string, 0, len(keys))
		for key := range keys {
			keep = append(keep, key.name)
		}
		encoded, err := json.Marshal(keep)
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`DELETE FROM _nb_instance_files WHERE collection={:c} AND record={:r} AND name NOT IN (SELECT value FROM json_each({:keep}))`).Bind(dbx.Params{"c": item.Collection, "r": item.ID, "keep": string(encoded)}).Execute()
		if err != nil {
			return err
		}
	}
	return nil
}
