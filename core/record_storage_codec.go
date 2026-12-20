package core

// RecordStorageCodec transforms selected persistence fields without exposing
// ciphertext to validation or mutating the caller's record during DB export.
// The codec is installed by trusted application code during bootstrap.
// Plugins using raw SQL must respect the database's own storage constraints.
type RecordStorageCodec interface {
	Encode(app App, record *Record, data map[string]any) error
	Decode(app App, records []*Record) error
}

const recordStorageCodecKey = "@novaRecordStorageCodec"

// SetRecordStorageCodec installs the optional trusted record storage codec.
func SetRecordStorageCodec(app App, codec RecordStorageCodec) {
	app.Store().Set(recordStorageCodecKey, codec)
}

func getRecordStorageCodec(app App) RecordStorageCodec {
	codec, _ := app.Store().Get(recordStorageCodecKey).(RecordStorageCodec)
	return codec
}

func encodeRecordStorage(app App, model Model, data map[string]any) error {
	codec := getRecordStorageCodec(app)
	if codec == nil {
		return nil
	}
	switch record := model.(type) {
	case *Record:
		return codec.Encode(app, record, data)
	case RecordProxy:
		return codec.Encode(app, record.ProxyRecord(), data)
	}
	return nil
}
