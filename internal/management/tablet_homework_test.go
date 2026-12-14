package management

import (
	"os"
	"testing"

	"familyrobot/internal/homework"
)

func TestTabletHomeworkResolver(t *testing.T) {
	s, _ := tabletFixture(t)
	file := s.opts.ConfigPath
	resolve := NewTabletHomeworkResolver(file, "home-a")
	check := func(want homework.Scope) {
		t.Helper()
		if got, err := resolve(); err != nil || got != want {
			t.Fatalf("got %v %v, want %v", got, err, want)
		}
	}
	check(homework.Scope{})
	id, _ := bindTablet(t, s, login(t, s, "family", "alice"))
	check(homework.Scope{Owner: "wechat_tablet:home-a", Device: id})
	// Both families authorize the same adult. Only the binding's own
	// family may see this tablet, even for a shared parent.
	if err := (ConfigStore{file}).Transaction(func(c *Config) error {
		c.Accounts[0].Memberships = append(c.Accounts[0].Memberships, Membership{FamilyID: "home-b", CanAddDevices: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := NewTabletHomeworkResolver(file, "home-b")(); err != nil || got != (homework.Scope{}) {
		t.Fatal("other family got tablet")
	}
	if err := (ConfigStore{file}).Transaction(func(c *Config) error {
		c.Accounts[0].Memberships[0].CanAddDevices = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(homework.Scope{})
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(); err == nil {
		t.Fatal("missing authority treated as revocation")
	}
}
