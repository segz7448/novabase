// Package filecrypt lets the owner encrypt uploaded files. It does nothing
// unless asked: with no environment variable set, files are stored as before.
//
//	NOVABASE_FILE_ENCRYPTION  aes-256-gcm, xchacha20-poly1305 or aegis-256
//	NOVABASE_FILE_KEY_FILE    key files, comma separated; the first protects
//	                          new files and all of them open old ones
package filecrypt

import (
	"errors"
	"os"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/seal"
	"github.com/segz7448/novabase/tools/sealedfs"
)

const (
	envAlgorithm = "NOVABASE_FILE_ENCRYPTION"
	envKeys      = "NOVABASE_FILE_KEY_FILE"
)

// Register applies the owner's choice to stored files. A choice that cannot be
// honored is an error, so that a server never stores a plain file by mistake.
func Register(app core.App) error {
	algorithm := seal.Algorithm(strings.TrimSpace(os.Getenv(envAlgorithm)))
	if algorithm == "off" || algorithm == "none" {
		algorithm = ""
	}
	paths := seal.SplitPaths(os.Getenv(envKeys))
	if algorithm == "" && len(paths) == 0 {
		return nil
	}
	if algorithm != "" {
		if err := seal.Available(algorithm); err != nil {
			return err
		}
	}
	if len(paths) == 0 {
		return errors.New("set " + envKeys + " to a key file; `novabase encryption keygen <file>` makes one")
	}
	keys, err := seal.LoadKeys(paths)
	if err != nil {
		return err
	}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		for _, path := range paths {
			if seal.Within(path, e.App.DataDir()) {
				return errors.New("keep the file key outside the data directory")
			}
		}
		return e.Next()
	})
	cipher := &sealedfs.Cipher{Algorithm: algorithm, Keys: keys}
	sealedfs.Install(app.Store(), cipher)
	app.Store().Set(core.StoreKeyFilesystemWrapper, cipher.Wrap)
	return nil
}
