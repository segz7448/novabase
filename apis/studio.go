package apis

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/egress"
	"github.com/segz7448/novabase/tools/router"
)

// bindStudioApi registers the NovaBase Studio api endpoints:
// JS hooks (edge functions) file management and the egress registry.
func bindStudioApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	subGroup := rg.Group("/studio").Bind(RequireSuperuserAuth())

	subGroup.GET("/hooks", listHookFiles)
	subGroup.GET("/hooks/{name}", readHookFile)
	subGroup.PUT("/hooks/{name}", writeHookFile)
	subGroup.POST("/hooks", createHookFile)
	subGroup.DELETE("/hooks/{name}", deleteHookFile)
	subGroup.GET("/egress", listEgress)
}

// hooksDir resolves the JS hooks directory the same way the jsvm plugin
// does by default (pb_hooks next to the data dir).
func hooksDir(e *core.RequestEvent) string {
	return filepath.Join(e.App.DataDir(), "../pb_hooks")
}

var validHookName = regexp.MustCompile(`^[A-Za-z0-9_\-]+(\.pb\.js|\.js)$`)

func hookPath(e *core.RequestEvent, name string) (string, error) {
	if !validHookName.MatchString(name) {
		return "", e.BadRequestError("Invalid hook file name.", nil)
	}
	return filepath.Join(hooksDir(e), name), nil
}

type hookFileInfo struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

func listHookFiles(e *core.RequestEvent) error {
	dir := hooksDir(e)

	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return e.JSON(http.StatusOK, []hookFileInfo{})
		}
		return e.InternalServerError("Failed to read the hooks directory.", err)
	}

	result := []hookFileInfo{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		result = append(result, hookFileInfo{
			Name:     entry.Name(),
			Size:     info.Size(),
			Modified: info.ModTime().UTC().Format(time.RFC3339),
		})
	}

	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })

	return e.JSON(http.StatusOK, result)
}

func readHookFile(e *core.RequestEvent) error {
	path, err := hookPath(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return e.NotFoundError("Missing hook file.", err)
		}
		return e.InternalServerError("Failed to read the hook file.", err)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"name":    filepath.Base(path),
		"content": string(raw),
	})
}

type hookFileForm struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

func writeHookFile(e *core.RequestEvent) error {
	path, err := hookPath(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}

	form := hookFileForm{}
	if err := e.BindBody(&form); err != nil {
		return e.BadRequestError("An error occurred while loading the submitted data.", err)
	}
	if len(form.Content) > 512*1024 {
		return e.BadRequestError("Hook file is too large (max 512KB).", nil)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return e.InternalServerError("Failed to create the hooks directory.", err)
	}

	if err := os.WriteFile(path, []byte(form.Content), 0o644); err != nil {
		return e.InternalServerError("Failed to write the hook file.", err)
	}

	return e.JSON(http.StatusOK, map[string]any{"name": filepath.Base(path), "size": len(form.Content)})
}

func createHookFile(e *core.RequestEvent) error {
	form := hookFileForm{}
	if err := e.BindBody(&form); err != nil {
		return e.BadRequestError("An error occurred while loading the submitted data.", err)
	}

	path, err := hookPath(e, form.Name)
	if err != nil {
		return err
	}

	if _, err := os.Stat(path); err == nil {
		return e.BadRequestError("A hook file with this name already exists.", nil)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return e.InternalServerError("Failed to create the hooks directory.", err)
	}

	if form.Content == "" {
		form.Content = "// NovaBase edge function\n// See the generated types.d.ts in this app data directory for the available APIs.\n"
	}

	if err := os.WriteFile(path, []byte(form.Content), 0o644); err != nil {
		return e.InternalServerError("Failed to write the hook file.", err)
	}

	return e.JSON(http.StatusOK, map[string]any{"name": filepath.Base(path), "size": len(form.Content)})
}

func deleteHookFile(e *core.RequestEvent) error {
	path, err := hookPath(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}

	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return e.NotFoundError("Missing hook file.", err)
		}
		return e.InternalServerError("Failed to delete the hook file.", err)
	}

	return e.JSON(http.StatusOK, map[string]any{"name": filepath.Base(path)})
}

func listEgress(e *core.RequestEvent) error {
	return e.JSON(http.StatusOK, map[string]any{
		"hosts":  egress.List(),
		"recent": egress.Recent(),
	})
}
