package management

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"
)

// DeviceID also identifies the binding generation. Never reuse a hardware ID
// or carry the old terminal's identity across a rebind.
type TabletBinding struct {
	DeviceID         string `json:"device_id"`
	FamilyID         string `json:"family_id"`
	ActorID          string `json:"actor_id"`
	CredentialDigest string `json:"credential_digest"`
}

func validateTablets(c Config, hardware, families map[string]bool) error {
	seenFamilies, seenDigests := map[string]bool{}, map[string]bool{}
	for _, d := range c.FactoryDevices {
		hardware[d.DeviceID] = true
	}
	for _, b := range c.Tablets {
		// Removing the authorizing member must disable access without
		// preventing another family manager from removing the record.
		if !ident.MatchString(b.ActorID) || !families[b.FamilyID] || seenFamilies[b.FamilyID] ||
			!device.MatchString(b.DeviceID) || hardware[b.DeviceID] ||
			!digest.MatchString(b.CredentialDigest) || seenDigests[b.CredentialDigest] {
			return ErrInvalid
		}
		hardware[b.DeviceID], seenFamilies[b.FamilyID], seenDigests[b.CredentialDigest] = true, true, true
	}
	return nil
}

// NewTabletGuard rereads the private config on every check, including during a call.
func NewTabletGuard(configPath string) func(string) bool {
	return func(id string) bool {
		c, e := LoadConfig(configPath)
		if e != nil {
			return false
		}
		for _, b := range c.Tablets {
			if b.DeviceID == id {
				return canAdd(c, b.ActorID, b.FamilyID)
			}
		}
		return false
	}
}

const familyTablets = "/api/family/tablets"

func tabletPath(path string) bool {
	return path == familyTablets || strings.HasPrefix(path, familyTablets+"/") ||
		path == "/api/tablet/ticket" || path == "/api/tablet/live" || tabletReminderPath(path) || path == tabletStudyPath || path == tabletStudyPath+"/cancel"
}

func (s *Server) tabletEndpoint(w http.ResponseWriter, r *http.Request, c Config) bool {
	path := r.URL.Path
	if !tabletPath(path) {
		return false
	}
	if s.opts.ConfigPath == "" || s.opts.MemoryControlSocket == "" {
		sourceError(w, ErrNotFound)
		return true
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" {
		sourceError(w, ErrInvalid)
		return true
	}
	if strings.HasPrefix(path, familyTablets) {
		a, ok := s.account(r, "family")
		if !ok {
			apiError(w, 401, "unauthenticated", "请先登录")
		} else {
			s.familyTablets(w, r, c, a.ID)
		}
		return true
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !digest.MatchString(token) || len(r.Header.Values("Authorization")) != 1 {
		onboardingError(w, errAuthentication)
		return true
	}
	switch {
	case tabletReminderPath(path):
		s.tabletReminder(w, r, tabletIdentity(c, token))
	case path == tabletStudyPath || path == tabletStudyPath+"/cancel":
		s.tabletStudy(w, r, tabletIdentity(c, token))
	case path == "/api/tablet/ticket" && r.Method == "POST":
		var empty struct{}
		if r.ContentLength != 0 && !decode(w, r, &empty) {
			return true
		}
		ticket, e := s.issueTabletTicket(r.Context(), token)
		if e != nil {
			onboardingError(w, e)
			return true
		}
		writeJSON(w, map[string]string{"ticket": ticket})
	case path == "/api/tablet/live" && r.Method == "GET":
		s.tabletLive(w, r, token)
	default:
		apiError(w, 405, "method_not_allowed", "请求方法不支持")
	}
	return true
}

func (s *Server) familyTablets(w http.ResponseWriter, r *http.Request, c Config, actor string) {
	path := r.URL.Path
	switch {
	case path == familyTablets && r.Method == "GET":
		out := []map[string]string{}
		for _, b := range c.Tablets {
			if canAdd(c, actor, b.FamilyID) {
				out = append(out, map[string]string{"device_id": b.DeviceID, "family_id": b.FamilyID})
			}
		}
		writeJSON(w, map[string]any{"tablets": out})
	case path == familyTablets && r.Method == "POST":
		var in struct {
			FamilyID string `json:"family_id"`
		}
		if !decode(w, r, &in) {
			return
		}
		var result map[string]string
		e := (ConfigStore{s.opts.ConfigPath}).Transaction(func(latest *Config) error {
			if _, ok := s.account(r, "family"); !ok || !canAdd(*latest, actor, in.FamilyID) {
				return ErrForbidden
			}
			for _, b := range latest.Tablets {
				if b.FamilyID == in.FamilyID {
					return errConflict
				}
			}
			id, e := randomHex(16)
			if e != nil {
				return e
			}
			token, e := randomHex(32)
			if e != nil {
				return e
			}
			b := TabletBinding{DeviceID: "dev_" + id, FamilyID: in.FamilyID, ActorID: actor, CredentialDigest: secretDigest(token)}
			latest.Tablets = append(latest.Tablets, b)
			result = map[string]string{"device_id": b.DeviceID, "credential": token}
			// Consume this login before the transaction lock passes to a
			// concurrent bind. A failed disk write requires another login.
			s.expireSession(w, r, "family")
			return nil
		})
		if e != nil {
			onboardingError(w, e)
			return
		}
		writeJSON(w, result)
	case r.Method == "DELETE" && device.MatchString(strings.TrimPrefix(path, familyTablets+"/")):
		id := strings.TrimPrefix(path, familyTablets+"/")
		e := (ConfigStore{s.opts.ConfigPath}).Transaction(func(latest *Config) error {
			if _, ok := s.account(r, "family"); !ok {
				return ErrForbidden
			}
			for i, b := range latest.Tablets {
				if b.DeviceID == id && canAdd(*latest, actor, b.FamilyID) {
					latest.Tablets = append(latest.Tablets[:i], latest.Tablets[i+1:]...)
					return nil
				}
			}
			return ErrNotFound
		})
		if e != nil {
			sourceError(w, e)
			return
		}
		s.revokeTablet(id)
		writeJSON(w, struct{}{})
	default:
		apiError(w, 405, "method_not_allowed", "请求方法不支持")
	}
}

type tabletTicket struct {
	id      string
	expires time.Time
}

type tabletCall struct {
	id     string
	cancel context.CancelFunc
}

func tabletIdentity(c Config, credential string) string {
	hash := secretDigest(credential)
	for _, b := range c.Tablets {
		if subtle.ConstantTimeCompare([]byte(b.CredentialDigest), []byte(hash)) == 1 && canAdd(c, b.ActorID, b.FamilyID) {
			return b.DeviceID
		}
	}
	return ""
}
func (s *Server) issueTabletTicket(ctx context.Context, credential string) (string, error) {
	var ticket string
	// Serialize authorization and registration with DELETE. Take the config
	// lock before s.mu, and release both before writing to the client.
	err := (ConfigStore{s.opts.ConfigPath}).WithSnapshot(ctx, func(c Config) error {
		id := tabletIdentity(c, credential)
		if id == "" {
			return errAuthentication
		}
		var e error
		ticket, e = randomHex(32)
		if e != nil {
			return e
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.tabletTickets == nil {
			s.tabletTickets = make(map[[32]byte]tabletTicket)
		}
		now := s.now()
		// Only the most recent pending ticket per tablet is needed.
		for k, pending := range s.tabletTickets {
			if !now.Before(pending.expires) || pending.id == id {
				delete(s.tabletTickets, k)
			}
		}
		if len(s.tabletTickets) >= 1024 {
			return ErrSource
		}
		s.tabletTickets[sha256.Sum256([]byte(ticket))] = tabletTicket{id, now.Add(30 * time.Second)}
		return nil
	})
	return ticket, err
}

func (s *Server) revokeTablet(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, ticket := range s.tabletTickets {
		if ticket.id == id {
			delete(s.tabletTickets, k)
		}
	}
	for call := range s.tabletCalls {
		if call.id == id {
			call.cancel()
		}
	}
}
