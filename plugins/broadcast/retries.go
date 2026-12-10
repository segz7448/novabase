package broadcast

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

const (
	retryTTL               = 24 * time.Hour
	retryPublisherCapacity = 10000
	retryInstanceCapacity  = 100000
)

var (
	retryKeyRe       = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	errRetryMismatch = errors.New("idempotency key was already used with another message")
	errRetryCapacity = errors.New("broadcast retry key capacity reached")
)

func ensureRetries(app core.App) error {
	if _, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_broadcast_retries (
		channel_id TEXT NOT NULL, scope TEXT NOT NULL, key TEXT NOT NULL,
		digest TEXT NOT NULL, message_id TEXT NOT NULL, expires INTEGER NOT NULL,
		PRIMARY KEY(channel_id, scope, key)) WITHOUT ROWID`).Execute(); err != nil {
		return err
	}
	if _, err := app.DB().NewQuery(`CREATE INDEX IF NOT EXISTS idx_nb_retry_scope ON _nb_broadcast_retries(scope, expires)`).Execute(); err != nil {
		return err
	}
	_, err := app.DB().NewQuery(`CREATE INDEX IF NOT EXISTS idx_nb_retry_expires ON _nb_broadcast_retries(expires)`).Execute()
	return err
}

func clearRetries(app core.App, channelID string) error {
	_, err := app.DB().Delete("_nb_broadcast_retries", dbx.HashExp{"channel_id": channelID}).Execute()
	return err
}

func pruneRetries(app core.App, now time.Time) error {
	_, err := app.DB().NewQuery(`DELETE FROM _nb_broadcast_retries WHERE expires <= {:now}`).Bind(dbx.Params{"now": now.Unix()}).Execute()
	return err
}

func payloadHash(event string, raw []byte) string {
	h := sha256.New()
	h.Write(raw)
	// JSON encodes control characters, so the separator cannot appear in raw.
	h.Write([]byte{0})
	h.Write([]byte(event))
	return hex.EncodeToString(h.Sum(nil))
}

func registerRetry(tx core.App, channelID, scope, key, digest, messageID string, now time.Time) (string, error) {
	params := dbx.Params{"channel": channelID, "scope": scope, "key": key, "now": now.Unix()}
	var storedID, storedDigest string
	err := tx.DB().NewQuery(`SELECT message_id, digest FROM _nb_broadcast_retries
		WHERE channel_id={:channel} AND scope={:scope} AND key={:key} AND expires > {:now}`).Bind(params).Row(&storedID, &storedDigest)
	if err == nil {
		if storedDigest != digest {
			return "", errRetryMismatch
		}
		return storedID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	// A full ledger fails closed rather than evicting live keys and rebroadcasting.
	var count int
	if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_broadcast_retries WHERE scope={:scope} AND expires > {:now}`).Bind(params).Row(&count); err != nil {
		return "", err
	}
	if count >= retryPublisherCapacity {
		return "", errRetryCapacity
	}
	if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_broadcast_retries WHERE expires > {:now}`).Bind(params).Row(&count); err != nil {
		return "", err
	}
	if count >= retryInstanceCapacity {
		return "", errRetryCapacity
	}
	params["digest"], params["message"], params["expires"] = digest, messageID, now.Add(retryTTL).Unix()
	_, err = tx.DB().NewQuery(`INSERT INTO _nb_broadcast_retries (channel_id, scope, key, digest, message_id, expires)
		VALUES ({:channel}, {:scope}, {:key}, {:digest}, {:message}, {:expires})
		ON CONFLICT(channel_id, scope, key) DO UPDATE SET digest=excluded.digest, message_id=excluded.message_id, expires=excluded.expires`).Bind(params).Execute()
	return messageID, err
}
