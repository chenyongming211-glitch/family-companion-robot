package management

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadConfigAtomicReplacement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		checks  int
		wantErr error
	}{
		{"private", 2, nil},
		{"continuous", 2, ErrInvalid},
		{"symlink", 1, ErrInvalid},
		{"public", 1, ErrInvalid},
		{"oversized", 1, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			cfg := Config{SchemaVersion: 1}
			if err := WritePrivateConfig(path, cfg); err != nil {
				t.Fatal(err)
			}
			cfg.Families = []FamilyConfig{{ID: "new", Name: "新家庭"}}
			checks := 0
			got, err := loadConfig(path, func(path string) (os.FileInfo, error) {
				st, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				checks++
				if checks > tc.checks {
					t.Fatal("unexpected extra config check")
				}
				if checks == 1 || tc.name == "continuous" {
					if err := WritePrivateConfig(path, cfg); err != nil {
						t.Fatal(err)
					}
					switch tc.name {
					case "symlink":
						if err := os.Rename(path, path+".target"); err != nil {
							t.Fatal(err)
						}
						err = os.Symlink(path+".target", path)
					case "public":
						err = os.Chmod(path, 0644)
					case "oversized":
						err = os.Truncate(path, (2<<20)+1)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				return st, nil
			})
			if err != tc.wantErr || checks != tc.checks {
				t.Fatalf("got (%v, %d checks), want (%v, %d checks)", err, checks, tc.wantErr, tc.checks)
			}
			if err == nil && (len(got.Families) != 1 || got.Families[0].ID != "new") {
				t.Fatal("did not read replacement config")
			}
			if err != nil && got.SchemaVersion != 0 {
				t.Fatal("returned config on error")
			}
		})
	}
}

func TestAuthorizationBinding(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cfg := Config{SchemaVersion: 1, Accounts: []AccountConfig{{ID: "a", Username: "a", Password: PasswordHash{Salt: "0123456789abcdef0123456789abcdef", Digest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Iterations: 600000}, Memberships: []Membership{{FamilyID: "f", Devices: []DeviceGrant{{DeviceID: "dev_0123456789abcdef0123456789abcdef", CanReadBody: true}}}}}}, Families: []FamilyConfig{{ID: "f", Name: "家"}}, Devices: []DeviceConfig{{ID: "dev_0123456789abcdef0123456789abcdef", Name: "机器人", Model: "微雪 ESP32-S3"}}, Bindings: []Binding{{ID: "b", Version: 1, FamilyID: "f", DeviceID: "dev_0123456789abcdef0123456789abcdef", From: start}}}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Authorize("a", "family", cfg.Devices[0].ID, start.Add(-time.Second), false); err == nil {
		t.Fatal("before binding allowed")
	}
	if _, err := cfg.Authorize("a", "family", cfg.Devices[0].ID, start, true); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Authorize("a", "admin", cfg.Devices[0].ID, start, true); err == nil {
		t.Fatal("non-admin allowed")
	}
}
