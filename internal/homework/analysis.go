package homework

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	VerdictCorrect      = "correct"
	VerdictIncorrect    = "incorrect"
	VerdictPartial      = "partial"
	VerdictInsufficient = "insufficient"
	VerdictUnanswered   = "unanswered"
)

var ErrInvalidAnalysis = errors.New("invalid homework analysis")

// Analysis contains private study material. None of these fields is a command.
type Analysis struct {
	Problem       string `json:"problem"`
	Answer        string `json:"answer"`
	Verdict       string `json:"verdict"`
	KeyFacts      string `json:"key_facts"`
	Reason        string `json:"reason"`
	Hint          string `json:"hint"`
	Clarification string `json:"clarification"`
}

func parseAnalysis(content string, oral bool) (Analysis, error) {
	if !utf8.ValidString(content) || !json.Valid([]byte(content)) {
		return Analysis{}, ErrInvalidAnalysis
	}
	// Require every field exactly once. Unmarshal alone silently accepts a
	// second verdict overwriting the first, even when the two conflict.
	var a Analysis
	fields := map[string]*string{
		"problem": &a.Problem, "answer": &a.Answer, "verdict": &a.Verdict,
		"key_facts": &a.KeyFacts, "reason": &a.Reason, "hint": &a.Hint,
		"clarification": &a.Clarification,
	}
	var comparison string
	if oral {
		fields["comparison"] = &comparison
	}
	dec := json.NewDecoder(strings.NewReader(content))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return Analysis{}, ErrInvalidAnalysis
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil {
			return Analysis{}, ErrInvalidAnalysis
		}
		value, ok := analysisField(dec, name)
		if !ok || utf8.RuneCountInString(value) > 1024 {
			return Analysis{}, ErrInvalidAnalysis
		}
		*fields[name] = strings.TrimSpace(value)
		delete(fields, name)
	}
	if len(fields) > 0 || !a.valid() {
		return Analysis{}, ErrInvalidAnalysis
	}
	if oral {
		// Check a closed comparison against the final judgment from the same
		// response, without interpreting free text or making a second call.
		verdict := map[string]string{
			"match": VerdictCorrect, "mismatch": VerdictIncorrect, "partial": VerdictPartial,
			"unknown": VerdictInsufficient, "unanswered": VerdictUnanswered,
		}
		if verdict[comparison] != a.Verdict {
			return Analysis{}, ErrInvalidAnalysis
		}
	}
	return a, nil
}

// The provider sometimes splits key facts into separate strings. Keep their
// order and apply the same length limit to the combined text.
func analysisField(dec *json.Decoder, name string) (string, bool) {
	token, err := dec.Token()
	if err != nil {
		return "", false
	}
	if s, ok := token.(string); ok {
		return s, true
	}
	if name != "key_facts" || token != json.Delim('[') {
		return "", false
	}
	var facts []string
	for dec.More() {
		var fact string
		if len(facts) >= 32 || dec.Decode(&fact) != nil || strings.TrimSpace(fact) == "" {
			return "", false
		}
		facts = append(facts, strings.TrimSpace(fact))
	}
	end, err := dec.Token()
	return strings.Join(facts, "；"), err == nil && end == json.Delim(']') && len(facts) != 0
}

func (a Analysis) valid() bool {
	if a.Reason == "" {
		return false
	}
	if a.Verdict == VerdictInsufficient {
		return a.Clarification != "" && a.Hint == ""
	}
	if a.Problem == "" || a.KeyFacts == "" || a.Hint == "" || a.Clarification != "" {
		return false
	}
	switch a.Verdict {
	case VerdictCorrect, VerdictIncorrect, VerdictPartial:
		return a.Answer != ""
	case VerdictUnanswered:
		return a.Answer == ""
	default:
		return false
	}
}
