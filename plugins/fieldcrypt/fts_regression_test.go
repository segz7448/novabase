package fieldcrypt_test

import (
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/fts"
	"net/http/httptest"
)

func TestProtectedFieldEnrollmentClearsSearchCopy(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", strings.Repeat("7a", 32))
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	fieldcrypt.Register(app)
	fts.MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	admins, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	admin := core.NewRecord(admins)
	admin.SetEmail("fts-fixture@example.test")
	admin.SetPassword("only-fixture-secret-5301")
	if err := app.Save(admin); err != nil {
		t.Fatal(err)
	}
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	col := core.NewBaseCollection("fixture_notes")
	col.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "body"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	rec.Set("title", "findablelabel")
	rec.Set("body", "syntheticoldcopy")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if ids, err := fts.Rank(app, col, "syntheticoldcopy", 5); err != nil || len(ids) != 1 {
		t.Fatal("missing legitimate pre-enrollment index fixture", ids, err)
	}
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("PUT", fieldcrypt.Base+"/rules", strings.NewReader(`{"collection":"fixture_notes","field":"body"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", token)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, request)
	if res.Code != 201 {
		t.Fatal("could not enroll fixture field", res.Code, res.Body.String())
	}
	if ids, err := fts.Rank(app, col, "syntheticoldcopy", 5); err != nil || len(ids) != 0 {
		t.Fatal("old search copy still visible", ids, err)
	}
	rec.Set("body", "syntheticnewcopy")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if ids, err := fts.Rank(app, col, "syntheticnewcopy", 5); err != nil || len(ids) != 0 {
		t.Fatal("updated field became searchable", ids, err)
	}
	if ids, err := fts.Rank(app, col, "findablelabel", 5); err != nil || len(ids) != 1 {
		t.Fatal("unprotected search field was lost", ids, err)
	}
}
