package apis

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

// Record versions give the record API optimistic concurrency. A record view
// with ?etag=1 returns an ETag for the stored row. An update or delete that sends it back in
// If-Match is applied only if the row is still the same, otherwise it fails with
// 412 and nothing is written. Requests without If-Match behave as before.

const (
	headerIfMatch = "If-Match"
	queryETag     = "etag"
)

var errRecordVersion = router.NewApiError(http.StatusPreconditionFailed,
	"The record changed since it was read. Load it again and retry.", nil)

// recordVersion returns the ETag of a record as loaded from the database.
//
// It covers every stored column, hidden ones included, so it is keyed with a
// server secret: a client cannot use it to guess values it is not allowed to see.
func recordVersion(app core.App, record *core.Record) (string, error) {
	superusers, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		return "", err
	}

	values, err := record.DBExport(app)
	if err != nil {
		return "", err
	}

	mac := hmac.New(sha256.New, []byte("novabase:record-version:v1:"+superusers.AuthToken.Secret))
	mac.Write([]byte(record.Collection().Id))
	mac.Write([]byte{0})
	if err := json.NewEncoder(mac).Encode(values); err != nil {
		return "", err
	}

	return `"` + hex.EncodeToString(mac.Sum(nil)[:16]) + `"`, nil
}

// checkRecordVersion must run in the same transaction as the write it guards.
func checkRecordVersion(tx core.App, collection *core.Collection, recordId, ifMatch string) error {
	current, err := tx.FindRecordById(collection, recordId)
	if err != nil {
		return errRecordVersion
	}

	version, err := recordVersion(tx, current)
	if err != nil {
		return err
	}

	for _, candidate := range strings.Split(ifMatch, ",") {
		if candidate = strings.TrimSpace(candidate); candidate == "*" || candidate == version {
			return nil
		}
	}

	return errRecordVersion
}
