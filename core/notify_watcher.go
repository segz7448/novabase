package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fatih/color"
	"github.com/fsnotify/fsnotify"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/routine"
	"github.com/segz7448/novabase/tools/security"
)

const systemHookIdNotifyWatcher = "__pbNotifyWatcherSystemHook__"

func (app *BaseApp) registerNotifyWatcherHooks() {
	var notifyWatcher atomic.Pointer[notifyDirWatcher]
	closeWatcher := func() {
		if current := notifyWatcher.Swap(nil); current != nil {
			current.close()
		}
	}

	instanceId := "@" + security.PseudorandomString(10)

	localNotifyDirPath := filepath.Join(app.DataDir(), LocalNotifyDirName)
	settingsFile := filepath.Join(localNotifyDirPath, "settings"+instanceId)
	collectionsFile := filepath.Join(localNotifyDirPath, "collections"+instanceId)

	// init
	app.OnBootstrap().Bind(&hook.Handler[*BootstrapEvent]{
		Id: systemHookIdNotifyWatcher,
		Func: func(e *BootstrapEvent) error {
			err := e.Next()
			if err != nil {
				return err
			}

			closeWatcher()
			watcher, err := createNotifyDirWatcher(e.App, instanceId, localNotifyDirPath)
			if err != nil {
				e.App.Logger().Warn("Notify dir watcher failure.", "error", err)
			} else {
				notifyWatcher.Store(watcher)
			}

			return nil
		},
		Priority: -998,
	})

	// Stop before database handles are cleared, including rebootstrap and tests
	// that do not terminate the app process.
	app.OnBootstrapClear().Bind(&hook.Handler[*BootstrapEvent]{
		Id: systemHookIdNotifyWatcher, Priority: -1000,
		Func: func(e *BootstrapEvent) error { closeWatcher(); return e.Next() },
	})
	app.OnTerminate().Bind(&hook.Handler[*TerminateEvent]{
		Id: systemHookIdNotifyWatcher,
		Func: func(e *TerminateEvent) error {
			closeWatcher()

			_ = os.Remove(settingsFile)
			_ = os.Remove(collectionsFile)

			return e.Next()
		},
		Priority: -998,
	})

	// ---------------------------------------------------------------

	settingsNotify := func(e *ModelEvent) error {
		err := e.Next()
		if err != nil || e.Model.PK() != paramsKeySettings {
			return err
		}

		if notifyWatcher.Load() != nil {
			if err := os.WriteFile(settingsFile, nil, 0644); err != nil {
				e.App.Logger().Warn("Failed to write watcher file", "error", err, "file", settingsFile)
			}
			_ = os.Remove(settingsFile)
		}

		return nil
	}
	app.OnModelAfterCreateSuccess(paramsTable).Bind(&hook.Handler[*ModelEvent]{
		Id:       systemHookIdNotifyWatcher,
		Func:     settingsNotify,
		Priority: 999,
	})
	app.OnModelAfterUpdateSuccess(paramsTable).Bind(&hook.Handler[*ModelEvent]{
		Id:       systemHookIdNotifyWatcher,
		Func:     settingsNotify,
		Priority: 999,
	})

	// ---------------------------------------------------------------

	collectionsNotify := func(e *CollectionEvent) error {
		if err := e.Next(); err != nil {
			return err
		}

		if notifyWatcher.Load() != nil {
			if err := os.WriteFile(collectionsFile, nil, 0644); err != nil {
				e.App.Logger().Warn("Failed to write watcher file", "error", err, "file", collectionsFile)
			}
			_ = os.Remove(collectionsFile)
		}

		return nil
	}
	app.OnCollectionAfterCreateSuccess().Bind(&hook.Handler[*CollectionEvent]{
		Id:       systemHookIdNotifyWatcher,
		Func:     collectionsNotify,
		Priority: 999,
	})
	app.OnCollectionAfterUpdateSuccess().Bind(&hook.Handler[*CollectionEvent]{
		Id:       systemHookIdNotifyWatcher,
		Func:     collectionsNotify,
		Priority: 999,
	})
	app.OnCollectionAfterDeleteSuccess().Bind(&hook.Handler[*CollectionEvent]{
		Id:       systemHookIdNotifyWatcher,
		Func:     collectionsNotify,
		Priority: 999,
	})
}

type notifyDirWatcher struct {
	watcher *fsnotify.Watcher
	done    chan struct{}
}

func (w *notifyDirWatcher) close() {
	_ = w.watcher.Close()
	<-w.done
}

func createNotifyDirWatcher(app App, instanceId string, localNotifyDirPath string) (*notifyDirWatcher, error) {
	// create the notify dir (if not already)
	err := os.MkdirAll(localNotifyDirPath, os.ModePerm)
	if err != nil {
		return nil, fmt.Errorf("failed to create a notify dir: %w", err)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("failed to init notify dir watcher: %w", err)
	}

	err = watcher.Add(localNotifyDirPath)
	if err != nil {
		_ = watcher.Close()
		return nil, fmt.Errorf("unable to watch notify dir: %w", err)
	}

	worker := &notifyDirWatcher{watcher: watcher, done: make(chan struct{})}
	routine.FireAndForget(func() {
		defer close(worker.done)
		// The worker owns one idle timer and serializes reloads. A burst can
		// contain both settings and schema writes; neither invalidation is lost.
		debounce := time.NewTimer(time.Hour)
		debounce.Stop()
		defer debounce.Stop()
		var tick <-chan time.Time
		var settings, collections bool
		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				if strings.HasSuffix(event.Name, instanceId) || !event.Has(fsnotify.Create) && !event.Has(fsnotify.Write) {
					continue
				}
				switch filename := filepath.Base(event.Name); {
				case strings.HasPrefix(filename, "settings@"):
					settings = true
				case strings.HasPrefix(filename, "collections@"):
					collections = true
				default:
					continue
				}
				debounce.Reset(50 * time.Millisecond)
				tick = debounce.C
			case <-tick:
				tick = nil
				if settings {
					app.Logger().Debug("Reloading settings after notify event")
					if err := app.ReloadSettings(); err != nil {
						app.Logger().Warn("Failed to reload app settings after notify", "error", err)
					}
				}
				if collections {
					app.Logger().Debug("Reloading cached collections after notify event")
					if err := app.ReloadCachedCollections(); err != nil {
						app.Logger().Warn("Failed to reload cached collections after notify", "error", err)
					}
				}
				settings, collections = false, false
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				if app.IsDev() && err != nil {
					color.Red("Notify dir watch error:", err)
				}
			}
		}
	})
	return worker, nil
}
