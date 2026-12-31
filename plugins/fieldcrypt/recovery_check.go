package fieldcrypt

import "strings"

// AuditValueReadable checks an audit value with the existing protection and
// the configured field key. It never returns or exports the clear value.
func AuditValueReadable(id, value string, version int) bool {
	return RecoveryValueReadable("_nb_audit", "diff", id, value, version)
}

// RecoveryValueReadable checks existing storage via the active codec without
// reading decrypted values into the recovery layer.
func RecoveryValueReadable(collection, field, id, value string, version int) bool {
	if storageBlank(collection, field, value) {
		return true
	}
	key, err := masterKey()
	if version == 1 && !strings.HasPrefix(value, prefix) {
		// The ordinary migration will still require a key before sealing old values.
		return err == nil
	}
	if err != nil {
		return false
	}
	if version == 1 {
		_, err = open(key, prefix, collection+"."+field, value)
	} else {
		_, err = openStorage(key, collection, field, id, value)
	}
	return err == nil
}
