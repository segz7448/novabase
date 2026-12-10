// Package featureflags provides versioned Boolean flags with stable, per-account rollouts.
package featureflags

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"net/http"
	"regexp"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/types"
)

const (
	path        = "/api/novabase/flags"
	maxFlags    = 100
	maxVersions = 100
)

var (
	keyRE       = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)
	errStale    = errors.New("flag version changed")
	errCapacity = errors.New("flag capacity reached")
)

type Config struct {
	DefaultEnabled bool `db:"default_enabled" json:"defaultEnabled"`
	RolloutEnabled bool `db:"rollout_enabled" json:"rolloutEnabled"`
	RolloutPercent int  `db:"rollout_percent" json:"rolloutPercent"`
}

type revision struct {
	Config
	Key          string `db:"key" json:"key"`
	Version      int    `db:"version" json:"version"`
	Actor        string `db:"actor" json:"actor"`
	Created      string `db:"created" json:"created"`
	RestoredFrom int    `db:"restored_from" json:"restoredFrom,omitempty"`
}

// MustRegister installs the feature flag endpoints and data storage.
func MustRegister(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return e.App.RunInTransaction(func(tx core.App) error {
			if _, err := tx.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_feature_flags (
				key TEXT PRIMARY KEY, version INTEGER NOT NULL) WITHOUT ROWID`).Execute(); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_feature_flag_versions (
				key TEXT NOT NULL, version INTEGER NOT NULL, default_enabled BOOLEAN NOT NULL,
				rollout_enabled BOOLEAN NOT NULL, rollout_percent INTEGER NOT NULL,
				actor TEXT NOT NULL, created TEXT NOT NULL, restored_from INTEGER NOT NULL,
				PRIMARY KEY(key, version)) WITHOUT ROWID`).Execute()
			return err
		})
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		admin := apis.RequireSuperuserAuth()
		e.Router.GET(path, listHTTP).Bind(admin, apis.SkipSuccessActivityLog())
		e.Router.GET(path+"/{key}/history", historyHTTP).Bind(admin, apis.SkipSuccessActivityLog())
		e.Router.PUT(path+"/{key}", saveHTTP).Bind(admin)
		e.Router.POST(path+"/{key}/rollback", rollbackHTTP).Bind(admin)
		e.Router.GET(path+"/{key}/evaluate", evaluateHTTP).Bind(apis.RequireAuth(), apis.SkipSuccessActivityLog())
		return e.Next()
	})
}

func current(app core.App, key string) (revision, error) {
	var r revision
	err := app.DB().NewQuery(`SELECT v.* FROM _nb_feature_flags f JOIN _nb_feature_flag_versions v
		ON v.key=f.key AND v.version=f.version WHERE f.key={:key}`).Bind(dbx.Params{"key": key}).One(&r)
	return r, err
}

func listHTTP(e *core.RequestEvent) error {
	rows := []revision{}
	if err := e.App.DB().NewQuery(`SELECT v.* FROM _nb_feature_flags f JOIN _nb_feature_flag_versions v
		ON v.key=f.key AND v.version=f.version ORDER BY f.key`).All(&rows); err != nil {
		return e.InternalServerError("Could not load flags.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"flags": rows})
}

func historyHTTP(e *core.RequestEvent) error {
	key := e.Request.PathValue("key")
	rows := []revision{}
	if err := e.App.DB().NewQuery(`SELECT * FROM _nb_feature_flag_versions WHERE key={:key} ORDER BY version DESC LIMIT {:limit}`).
		Bind(dbx.Params{"key": key, "limit": maxVersions}).All(&rows); err != nil {
		return e.InternalServerError("Could not load flag history.", err)
	}
	if len(rows) == 0 {
		return e.NotFoundError("Unknown feature flag.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"versions": rows})
}

func saveHTTP(e *core.RequestEvent) error {
	key := e.Request.PathValue("key")
	if !keyRE.MatchString(key) {
		return e.BadRequestError("Invalid feature flag key.", nil)
	}
	var in struct {
		DefaultEnabled  *bool `json:"defaultEnabled"`
		RolloutEnabled  *bool `json:"rolloutEnabled"`
		RolloutPercent  *int  `json:"rolloutPercent"`
		ExpectedVersion *int  `json:"expectedVersion"`
	}
	if err := e.BindBody(&in); err != nil || in.ExpectedVersion == nil || *in.ExpectedVersion < 0 ||
		in.DefaultEnabled == nil || in.RolloutEnabled == nil || in.RolloutPercent == nil || *in.RolloutPercent < 0 || *in.RolloutPercent > 100 {
		return e.BadRequestError("Set both Boolean values, a rollout from 0 to 100, and the expected version (0 when creating).", err)
	}
	r, err := change(e.App, key, e.Auth.Id, *in.ExpectedVersion, 0, Config{*in.DefaultEnabled, *in.RolloutEnabled, *in.RolloutPercent})
	return writeResponse(e, r, err)
}

func rollbackHTTP(e *core.RequestEvent) error {
	key := e.Request.PathValue("key")
	var in struct {
		Version         int `json:"version"`
		ExpectedVersion int `json:"expectedVersion"`
	}
	if err := e.BindBody(&in); err != nil || !keyRE.MatchString(key) || in.Version <= 0 || in.Version >= in.ExpectedVersion {
		return e.BadRequestError("Select a previous version and provide the current version.", err)
	}
	r, err := change(e.App, key, e.Auth.Id, in.ExpectedVersion, in.Version, Config{})
	return writeResponse(e, r, err)
}

func writeResponse(e *core.RequestEvent, r revision, err error) error {
	switch {
	case errors.Is(err, errStale):
		return e.JSON(http.StatusConflict, map[string]any{"status": http.StatusConflict, "message": "The active version changed. Refresh and try again.", "data": map[string]string{"code": "flag_version_changed"}})
	case errors.Is(err, errCapacity):
		return e.BadRequestError("This instance already has the maximum number of flags.", nil)
	case errors.Is(err, sql.ErrNoRows):
		return e.NotFoundError("The requested flag version is unavailable.", nil)
	case err != nil:
		return e.InternalServerError("Could not save feature flag.", err)
	default:
		return e.JSON(http.StatusOK, r)
	}
}

func change(app core.App, key, actor string, expected, restore int, cfg Config) (revision, error) {
	r := revision{Config: cfg, Key: key, Version: expected + 1, Actor: actor, RestoredFrom: restore}
	err := app.RunInTransaction(func(tx core.App) error {
		prev, err := current(tx, key)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if prev.Version != expected {
			return errStale
		}
		if restore != 0 {
			var target revision
			if err := tx.DB().Select().From("_nb_feature_flag_versions").Where(dbx.HashExp{"key": key, "version": restore}).One(&target); err != nil {
				return err
			}
			r.Config = target.Config
		} else if expected != 0 && prev.Config == cfg {
			r = prev
			return nil
		}
		if expected == 0 {
			var n int
			if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_feature_flags`).Row(&n); err != nil {
				return err
			}
			if n >= maxFlags {
				return errCapacity
			}
			if _, err := tx.DB().Insert("_nb_feature_flags", dbx.Params{"key": key, "version": r.Version}).Execute(); err != nil {
				return err
			}
		} else if _, err := tx.DB().Update("_nb_feature_flags", dbx.Params{"version": r.Version}, dbx.HashExp{"key": key}).Execute(); err != nil {
			return err
		}
		r.Created = types.NowDateTime().String()
		if _, err := tx.DB().Insert("_nb_feature_flag_versions", dbx.Params{
			"key": key, "version": r.Version, "default_enabled": r.DefaultEnabled, "rollout_enabled": r.RolloutEnabled,
			"rollout_percent": r.RolloutPercent, "actor": r.Actor, "created": r.Created, "restored_from": r.RestoredFrom,
		}).Execute(); err != nil {
			return err
		}
		_, err = tx.DB().Delete("_nb_feature_flag_versions", dbx.NewExp("key={:key} AND version <= {:floor}", dbx.Params{"key": key, "floor": r.Version - maxVersions})).Execute()
		return err
	})
	return r, err
}

func selected(cfg Config, key, subject string) bool {
	sum := sha256.Sum256([]byte(key + "\x00" + subject))
	if binary.BigEndian.Uint64(sum[:8])%10000 < uint64(cfg.RolloutPercent*100) {
		return cfg.RolloutEnabled
	}
	return cfg.DefaultEnabled
}

// Evaluate returns the flag value for an authenticated record. A missing flag is
// sql.ErrNoRows, so callers can use their own safe fallback.
func Evaluate(app core.App, auth *core.Record, key string) (bool, int, error) {
	if auth == nil {
		return false, 0, errors.New("feature flag evaluation requires an authenticated record")
	}
	r, err := current(app, key)
	if err != nil {
		return false, 0, err
	}
	return selected(r.Config, key, auth.Collection().Id+":"+auth.Id), r.Version, nil
}

func evaluateHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "private, no-store")
	key := e.Request.PathValue("key")
	enabled, version, err := Evaluate(e.App, e.Auth, key)
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Unknown feature flag.", nil)
	}
	if err != nil {
		return e.InternalServerError("Could not evaluate feature flag.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"key": key, "version": version, "enabled": enabled})
}
