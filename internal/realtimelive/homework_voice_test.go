package realtimelive

import "testing"

func TestHomeworkVoiceLease(t *testing.T) {
	c := newHomeworkClient(t)
	// A process-wide device option does not authorize another conversation.
	if (&Session{cfg: c.app.cfg}).sessionFacts()["homework_enabled"] == true {
		t.Fatal("unbound conversation received homework")
	}
	c.connect(true)
	c.app.mu.Lock()
	session := c.app.leases[c.id].homework
	c.app.mu.Unlock()
	if session == nil || session.sessionFacts()["homework_enabled"] == true {
		t.Fatal("voice-only client advertised an unseen panel")
	}
	c.do(c.request("GET", "/homework?invalid", ""), 400)
	if session.sessionFacts()["homework_enabled"] == true {
		t.Fatal("failed query enabled upload guidance")
	}
	c.do(c.request("GET", "/homework", ""), 200)
	if session.sessionFacts()["homework_enabled"] != true {
		t.Fatal("active Mac cannot describe its upload button")
	}
	c.app.mu.Lock()
	c.app.leases[c.id].revoked = true
	c.app.mu.Unlock()
	if session.sessionFacts()["homework_enabled"] == true {
		t.Fatal("revoked lease still advertises homework")
	}
	c.disconnect()
	c.connect(true)
	if session.sessionFacts()["homework_enabled"] == true {
		t.Fatal("reconnect reactivated old homework guidance")
	}
	c.app.mu.Lock()
	next := c.app.leases[c.id].homework
	c.app.mu.Unlock()
	if next == nil || next.sessionFacts()["homework_enabled"] == true {
		t.Fatal("reconnect inherited previous panel")
	}
	c.do(c.request("GET", "/homework", ""), 200)
	if next.sessionFacts()["homework_enabled"] != true || session.sessionFacts()["homework_enabled"] == true {
		t.Fatal("panel activation did not stay on its own session")
	}
}
