package main

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"familyrobot/internal/homework"
	"familyrobot/internal/management"
	"familyrobot/internal/realtimelive"
)

func TestTabletHomeworkPrivateDispatch(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := realtimelive.Config{URL: "wss://dashscope.aliyuncs.com", Key: "test"}
		want := 404
		if enabled {
			cfg.TabletHomework = func() (homework.Scope, error) { return homework.Scope{}, nil }
			want = 403
		}
		app := realtimelive.NewServer(cfg, nil, t.TempDir(), "test")
		if err := app.InitializationError(); err != nil {
			t.Fatal(err)
		}
		defer app.CloseActive(t.Context())
		private := privateControlHandler(app, "")
		for _, path := range []string{"/tablet/homework", "/tablet/homework/cancel"} {
			w := httptest.NewRecorder()
			private.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code != want {
				t.Errorf("private enabled=%t %s got %d want %d", enabled, path, w.Code, want)
			}
			w = httptest.NewRecorder()
			app.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code != 404 {
				t.Fatal("public path")
			}
		}
	}
}

func TestTabletHomeworkConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := management.Config{SchemaVersion: 1, Families: []management.FamilyConfig{{ID: "home", Name: "家庭"}}}
	if err := management.WritePrivateConfig(path, c); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, socket, family string
		valid                bool
	}{
		{"", "", "", true},
		{path, "", "home", false},
		{"", "socket", "home", false},
		{path, "socket", "typo", false},
		{path, "socket", "home", true},
	} {
		var cfg realtimelive.Config
		err := configureTabletHomework(&cfg, tc.path, tc.socket, tc.family)
		if (err == nil) != tc.valid || (cfg.TabletHomework != nil) != (tc.valid && tc.family != "") {
			t.Errorf("family %q socket %q: err=%v enabled=%v", tc.family, tc.socket, err, cfg.TabletHomework != nil)
		}
	}
}
