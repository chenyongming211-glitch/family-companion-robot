package speakerlive

import "testing"

// The helper's observation frame carries an optional diagnostic score. The
// decoder must accept exactly seven fields; a seventh field silently rejected
// the whole observer and disabled filtering for the session.
func TestDecodeEventAcceptsObservationScore(t *testing.T) {
	withScore := []byte(`{"event":"observation","evidence":"turn_taking_test","id":1,"label":"guest_1","duration_ms":1800,"reason":"candidate","score":0.71}`)
	event, err := decodeEvent(withScore)
	if err != nil {
		t.Fatalf("score frame rejected: %v", err)
	}
	if event.Score != 0.71 {
		t.Fatalf("score=%v, want 0.71", event.Score)
	}
	without := []byte(`{"event":"observation","evidence":"turn_taking_test","id":1,"label":"guest_1","duration_ms":1800,"reason":"candidate"}`)
	if _, err := decodeEvent(without); err != nil {
		t.Fatalf("frame without score rejected: %v", err)
	}
	bad := []byte(`{"event":"observation","evidence":"turn_taking_test","id":1,"label":"guest_1","duration_ms":1800,"reason":"candidate","score":2.5}`)
	if _, err := decodeEvent(bad); err == nil {
		t.Fatal("out-of-range score accepted")
	}
	extra := []byte(`{"event":"observation","evidence":"turn_taking_test","id":1,"label":"guest_1","duration_ms":1800,"reason":"candidate","score":0.5,"other":1}`)
	if _, err := decodeEvent(extra); err == nil {
		t.Fatal("unknown field accepted")
	}
}
