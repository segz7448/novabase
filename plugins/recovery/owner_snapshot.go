package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
)

type snapshotManifest struct {
	Format      int               `json:"format"`
	Version     string            `json:"version"`
	Created     string            `json:"createdUtc"`
	Reason      string            `json:"reason"`
	Settings    string            `json:"settingsState"`
	Files       map[string]string `json:"sha256"`
	Storage     []storageItem     `json:"localStorage"`
	StorageNote string            `json:"storageNote"`
}
type storageItem struct {
	Path    string `json:"path"`
	Size    int64  `json:"bytes"`
	Updated string `json:"modifiedUtc"`
}

func pathWithin(parent, child string) bool {
	r, err := filepath.Rel(parent, child)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

func rescueRoot(app core.App) (string, error) {
	data, err := filepath.Abs(app.DataDir())
	if err != nil {
		return "", err
	}
	if target, err := filepath.EvalSymlinks(data); err == nil {
		data = target
	}
	location := os.Getenv("NOVABASE_RESCUE_DIR")
	if location == "" {
		sibling := filepath.Join(filepath.Dir(data), "."+filepath.Base(data)+"-rescue")
		inside := filepath.Join(data, rescueDirName)
		if useInsideRescue(inside, sibling) {
			return inside, nil
		}
		location = sibling
	}
	if !filepath.IsAbs(location) {
		return "", errors.New("NOVABASE_RESCUE_DIR must be an absolute private path outside the deployment directory")
	}
	location = filepath.Clean(location)
	parent := filepath.Dir(location)
	if p, err := filepath.EvalSymlinks(parent); err == nil {
		location = filepath.Join(p, filepath.Base(location))
	}
	if pathWithin(data, location) || pathWithin(location, data) {
		return "", errors.New("rescue snapshots must live outside the deployment directory")
	}
	return location, nil
}

// rescueDirName holds rescue snapshots inside the data directory when nothing
// can be created beside it, as with a container volume mounted at /pb_data.
const rescueDirName = ".nb-rescue"

func useInsideRescue(inside, sibling string) bool {
	if info, err := os.Lstat(inside); err == nil && info.IsDir() {
		return true
	}
	if _, err := os.Lstat(sibling); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	probe, err := os.MkdirTemp(filepath.Dir(sibling), ".nb-probe-")
	if err != nil {
		return true
	}
	_ = os.Remove(probe)
	return false
}

func hasSnapshot(root string) bool {
	items, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, i := range items {
		if i.IsDir() && validID(i.Name()) {
			return true
		}
	}
	return false
}

func fileHash(ctx context.Context, path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("snapshot entry must be a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	digest := sha256.New()
	if _, err = io.Copy(digest, contextReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func syncDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (s *ownerService) snapshot(ctx context.Context, reason string, r inspection) (string, error) {
	if err := privateDir(s.root); err != nil {
		return "", err
	}
	work, err := os.MkdirTemp(s.root, ".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	m := snapshotManifest{Format: 1, Version: s.version, Created: time.Now().UTC().Format(time.RFC3339Nano), Reason: reason,
		Settings: "Settings row retained exactly as stored in data.db", Files: map[string]string{}, Storage: []storageItem{},
		StorageNote: "Local metadata only. File contents and external object storage are not part of this rescue snapshot."}
	if r.settingsFault {
		m.Settings = "Unreadable settings row retained exactly as stored in data.db"
	}
	for _, name := range []string{"data.db", "auxiliary.db"} {
		src := s.path(name)
		if _, err := os.Lstat(src); name != "data.db" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		target := filepath.Join(work, name)
		if _, err := sqlitereplica.SnapshotFile(ctx, src, target); err != nil {
			return "", err
		}
		hash, err := fileHash(ctx, target)
		if err != nil {
			return "", err
		}
		m.Files[name] = hash
	}
	local := s.path(core.LocalStorageDirName)
	if _, err = os.Lstat(local); err == nil {
		err = filepath.WalkDir(local, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				return nil
			}
			if len(m.Storage) >= 500000 {
				return errors.New("storage manifest entry limit reached")
			}
			relative, err := filepath.Rel(local, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("local storage contains a link or special file; cannot snapshot it safely")
			}
			m.Storage = append(m.Storage, storageItem{Path: filepath.ToSlash(relative), Size: info.Size(), Updated: info.ModTime().UTC().Format(time.RFC3339Nano)})
			return nil
		})
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(work, "manifest.json")
	if err = writePrivate(path, manifest); err != nil {
		return "", err
	}
	if err = os.Chmod(path, 0400); err != nil {
		return "", err
	}
	if err = syncDirectory(work); err != nil {
		return "", err
	}
	final := filepath.Join(s.root, randomID())
	if err = os.Rename(work, final); err != nil {
		return "", err
	}
	if err = syncDirectory(s.root); err != nil {
		return "", err
	}
	if err = syncDirectory(filepath.Dir(s.root)); err != nil {
		return "", err
	}
	return final, nil
}

func snapshotReady(root, id string) bool {
	if !validID(id) {
		return false
	}
	for _, name := range []string{"manifest.json", "data.db"} {
		st, err := os.Lstat(filepath.Join(root, id, name))
		if err != nil || !st.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func verifySnapshot(ctx context.Context, path string) (snapshotManifest, error) {
	var m snapshotManifest
	raw, err := readLimitedFile(filepath.Join(path, "manifest.json"), 128<<20)
	if err != nil || json.Unmarshal(raw, &m) != nil || m.Format != 1 || m.Files["data.db"] == "" {
		return m, errors.New("invalid rescue manifest")
	}
	for f, want := range m.Files {
		if f != "data.db" && f != "auxiliary.db" {
			return m, errors.New("unknown rescue snapshot entry")
		}
		actual, err := fileHash(ctx, filepath.Join(path, f))
		if err != nil || want != actual {
			return m, errors.New("rescue snapshot checksum failed")
		}
		if err = sqlitereplica.Verify(ctx, filepath.Join(path, f)); err != nil {
			return m, errors.New("rescue snapshot integrity check failed")
		}
	}
	return m, nil
}
