package management

import "familyrobot/internal/homework"

// NewTabletHomeworkResolver returns an empty scope only for a confirmed
// absence of authority. A failed private read must never trigger deletion.
func NewTabletHomeworkResolver(path, family string) func() (homework.Scope, error) {
	return func() (homework.Scope, error) {
		c, err := LoadConfig(path)
		if err != nil {
			return homework.Scope{}, err
		}
		if !ident.MatchString(family) {
			return homework.Scope{}, ErrInvalid
		}
		for _, b := range c.Tablets {
			if b.FamilyID == family && canAdd(c, b.ActorID, family) {
				return homework.Scope{Owner: "wechat_tablet:" + family, Device: b.DeviceID}, nil
			}
		}
		return homework.Scope{}, nil
	}
}
