package recovery

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const proofMax = 4096

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var errProof = errors.New("The owner proof was not accepted.")

func validID(id string) bool { return idPattern.MatchString(id) }
func randomID() string       { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func randomProof() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func codeHash(kit, code string) [32]byte {
	return sha256.Sum256([]byte("NovaBase recovery code v1\x00" + kit + "\x00" + code))
}

type signedProof struct {
	Version   int    `json:"version"`
	Kind      string `json:"kind"`
	Kit       string `json:"kit"`
	Token     string `json:"token"`
	Plan      string `json:"plan,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
	Signature []byte `json:"signature"`
}

func (p signedProof) signedBytes() []byte {
	return fmt.Appendf(nil, "NovaBase owner proof v1\n%s\n%s\n%s\n%s\n%d", p.Kind, p.Kit, p.Token, p.Plan, p.Expires)
}

type ownerProof struct {
	Code   string
	Signed []byte
}

func (p ownerProof) verify(st recoveryState, plan string, now time.Time) (string, error) {
	if !validID(st.kit) {
		return "", errProof
	}
	if p.Code != "" && len(p.Signed) == 0 {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(p.Code))
		if err != nil || len(b) != 32 {
			return "", errProof
		}
		hash := codeHash(st.kit, strings.TrimSpace(p.Code))
		if subtle.ConstantTimeCompare(hash[:], st.codeHash) == 1 {
			return "", nil
		}
		return "", errProof
	}
	if p.Code != "" || len(p.Signed) == 0 || len(p.Signed) > proofMax {
		return "", errProof
	}
	var f signedProof
	if json.Unmarshal(p.Signed, &f) != nil || f.Version != 1 || f.Kit != st.kit || !validID(f.Token) {
		return "", errProof
	}
	switch f.Kind {
	case "recovery-file":
		if f.Plan == "" && f.Expires == 0 && len(st.filePub) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(st.filePub), f.signedBytes(), f.Signature) {
			return "", nil
		}
	case "agt-owner-approval":
		if plan != "" && f.Plan == plan && f.Token != st.lastAGT && f.Expires >= now.Unix() && f.Expires <= now.Add(5*time.Minute).Unix() && len(st.agtPub) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(st.agtPub), f.signedBytes(), f.Signature) {
			return f.Token, nil
		}
	}
	return "", errProof
}

func privateDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return errors.New("expected a private, non-symlink directory")
	}
	return nil
}

func writePrivate(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

func readLimitedFile(path string, max int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(max) {
		return nil, errors.New("expected a small regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max+1)))
	if err != nil || len(data) > max {
		return nil, errors.New("file could not be read")
	}
	return data, nil
}

func (s *ownerService) createKit(ctx context.Context, output string, rotate bool, p ownerProof) (string, error) {
	// A local deployment operator may enroll once while healthy. All later
	// changes must prove an existing owner, even on the same command line.
	r, err := s.inspect(ctx)
	if err != nil || r.fresh || r.fault != "" {
		return "", errors.New("Finish setup or restore healthy startup before provisioning a recovery kit.")
	}
	if r.admins == 0 {
		return "", errors.New("Create the first superuser before provisioning a recovery kit.")
	}
	abs, err := filepath.Abs(output)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	abs = filepath.Join(parent, filepath.Base(abs))
	live, err := filepath.EvalSymlinks(s.app.DataDir())
	if err != nil {
		return "", err
	}
	live, err = filepath.Abs(live)
	if err != nil {
		return "", err
	}
	if pathWithin(live, abs) || pathWithin(s.root, abs) {
		return "", errors.New("Keep the recovery kit outside the deployment and rescue snapshot directories.")
	}
	db, err := s.writeDB(ctx)
	if err != nil {
		return "", err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	st, err := readState(ctx, tx)
	if err != nil {
		return "", err
	}
	if rotate {
		if _, err = p.verify(st, "", time.Now()); err != nil {
			return "", err
		}
		if _, err = s.snapshot(ctx, "recovery-kit-rotation", r); err != nil {
			return "", err
		}
	} else if st.kit != "" {
		return "", errors.New("A recovery kit already exists; use recovery rotate with current owner proof.")
	}
	if err = os.Mkdir(abs, 0700); err != nil {
		return "", errors.New("Choose a new directory for the private recovery kit.")
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(abs)
		}
	}()
	kit, code := randomID(), randomProof()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	defer clear(key)
	file := signedProof{Version: 1, Kind: "recovery-file", Kit: kit, Token: randomID()}
	file.Signature = ed25519.Sign(key, file.signedBytes())
	body, err := json.Marshal(file)
	if err != nil {
		return "", err
	}
	if err = writePrivate(filepath.Join(abs, "recovery-code.txt"), []byte(code+"\n")); err != nil {
		return "", err
	}
	if err = writePrivate(filepath.Join(abs, "nova-recovery.json"), body); err != nil {
		return "", err
	}
	if err = syncDirectory(abs); err != nil {
		return "", err
	}
	if err = syncDirectory(parent); err != nil {
		return "", err
	}
	hash := codeHash(kit, code)
	if _, err = tx.ExecContext(ctx, stateDDL); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO _nb_owner_recovery(id,kit_id,code_hash,file_pub) VALUES(1,?,?,?) ON CONFLICT(id) DO UPDATE SET kit_id=excluded.kit_id,code_hash=excluded.code_hash,file_pub=excluded.file_pub,tested='',last_agt_approval=''`, kit, hash[:], pub); err != nil {
		return "", err
	}
	// If commit returns an uncertain I/O error the new kit may already be
	// authoritative. Keep it available instead of destroying the sole proof.
	committed = true
	if err = tx.Commit(); err != nil {
		return "", errors.New("Kit activation could not be confirmed. Keep both kits until recovery status confirms which one is active.")
	}
	return abs, nil
}

func (s *ownerService) proveKit(ctx context.Context, p ownerProof, agtPub []byte) error {
	db, err := s.writeDB(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := readState(ctx, tx)
	if err != nil {
		return err
	}
	if _, err = p.verify(st, "", time.Now()); err != nil {
		return err
	}
	if agtPub == nil {
		_, err = tx.ExecContext(ctx, `UPDATE _nb_owner_recovery SET tested=? WHERE id=1`, time.Now().UTC().Format(time.RFC3339))
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE _nb_owner_recovery SET agt_pub=?, last_agt_approval='' WHERE id=1`, agtPub)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func verifyConditionalExec(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("the database changed since the repair preview")
	}
	return nil
}
