package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"familyrobot/internal/management"
	"familyrobot/internal/realtimelive"
)

func TestReminderTabletConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	password, e := management.HashPassword("synthetic-reminder")
	if e != nil {
		t.Fatal(e)
	}
	c := management.Config{SchemaVersion: 1, Families: []management.FamilyConfig{{ID: "home", Name: "测试家庭"}}, Accounts: []management.AccountConfig{{ID: "parent", Username: "parent", Password: password, Memberships: []management.Membership{{FamilyID: "home", CanAddDevices: true}}}}}
	if err := management.WritePrivateConfig(path, c); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, socket, family string
		ok                   bool
	}{{"", "", "", true}, {path, "", "home", false}, {"", "socket", "home", false}, {path, "socket", "missing", false}, {path, "socket", "home", true}} {
		var cfg realtimelive.Config
		err := configureTabletReminders(&cfg, tc.path, tc.socket, tc.family)
		if (err == nil) != tc.ok || (cfg.TabletReminders != nil) != (tc.ok && tc.family != "") || cfg.TabletHomework != nil {
			t.Fatal("invalid opt-in", tc.family, err)
		}
	}
	var cfg realtimelive.Config
	if err := configureTabletReminders(&cfg, path, "socket", "home"); err != nil {
		t.Fatal(err)
	}
	app := realtimelive.NewServer(cfg, nil, t.TempDir(), "test")
	defer app.CloseActive(t.Context())
	id := "dev_" + strings.Repeat("a", 32)
	check := func(want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/tablet/reminders", nil)
		r.Header.Set("X-Tablet-ID", id)
		w := httptest.NewRecorder()
		privateControlHandler(app, path).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal("private reminder route", w.Code, want)
		}
		w = httptest.NewRecorder()
		app.Handler().ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatal("private route on regular listener")
		}
	}
	check(403)
	c.Tablets = []management.TabletBinding{{DeviceID: id, ActorID: "parent", FamilyID: "home", CredentialDigest: strings.Repeat("a", 64)}}
	if err := management.WritePrivateConfig(path, c); err != nil {
		t.Fatal(err)
	}
	check(200)
	req := httptest.NewRequest("POST", "/tablet/reminders/audio", nil)
	req.Header.Set("X-Tablet-ID", id)
	req.Header.Set("X-Reminder-ID", strings.Repeat("c", 32))
	w := httptest.NewRecorder()
	privateControlHandler(app, path).ServeHTTP(w, req)
	if w.Code != 409 {
		t.Error("missing private audio route", w.Code)
	}
	c.Accounts[0].Memberships[0].CanAddDevices = false
	if err := management.WritePrivateConfig(path, c); err != nil {
		t.Fatal(err)
	}
	check(403)
}
