package management

import (
	"familyrobot/internal/homework"
	"familyrobot/internal/reminder"
)

// Only confirmed absence is a revocation. A read failure must not delete
// homework or pending reminders.
func tabletBinding(path, family string) (string, string, error) {
	c, err := LoadConfig(path)
	if err != nil {
		return "", "", err
	}
	if !ident.MatchString(family) {
		return "", "", ErrInvalid
	}
	for _, b := range c.Tablets {
		if b.FamilyID == family && canAdd(c, b.ActorID, family) {
			return "wechat_tablet:" + family, b.DeviceID, nil
		}
	}
	return "", "", nil
}

func NewTabletHomeworkResolver(path, family string) func() (homework.Scope, error) {
	return func() (homework.Scope, error) {
		owner, device, err := tabletBinding(path, family)
		return homework.Scope{Owner: owner, Device: device}, err
	}
}

func NewTabletReminderResolver(path, family string) func() (reminder.Target, error) {
	return func() (reminder.Target, error) {
		owner, device, err := tabletBinding(path, family)
		return reminder.Target{Owner: owner, Device: device}, err
	}
}
