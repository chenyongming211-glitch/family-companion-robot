package homework

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode"
)

// The structural validator cannot determine whether a well-formed answer
// actually agrees with a particular worksheet. These checks are test-only.
type exercise struct{ name, problem, correct, wrong string }

var exercises = []exercise{
	{"carry", "36+27", "63", "53"},
	{"borrow", "82-47", "35", "45"},
	{"double", "48+57", "105", "95"},
}

func TestGradingReview(t *testing.T) {
	e := exercises[0]
	if got := e.review(result("63"), e.correct, VerdictInsufficient); got != "clarification" {
		t.Fatal("forced verdict on an obscured problem must be reviewed")
	}
	for _, tc := range []struct{ problem, answer, facts, verdict, want string }{
		{"36 + 27 =", "53", "36+27=63", "incorrect", ""},
		{"136+27", "53", "36+27=63", "incorrect", "problem"},
		{"36+27", "153", "36+27=63", "incorrect", "answer"},
		{"36+27", "53", "36+27=163", "incorrect", "calculation"},
		{"36+27", "53", "36+27=63", "correct", "verdict"},
	} {
		a := Analysis{Problem: tc.problem, Answer: tc.answer, KeyFacts: tc.facts, Verdict: tc.verdict, Reason: "比较计算结果", Hint: "检查进位"}
		if !a.valid() {
			t.Fatal("expected a structurally valid result")
		}
		if got := e.review(a, e.wrong, VerdictIncorrect); got != tc.want {
			t.Errorf("review=%q want %q", got, tc.want)
		}
	}
}

// A format difference also calls for human review. Never use this narrow
// arithmetic comparison to grade children's work in the product.
func (e exercise) review(a Analysis, answer, verdict string) string {
	if verdict == VerdictInsufficient {
		if a.Verdict != verdict || a.Clarification == "" || a.Hint != "" {
			return "clarification"
		}
		return ""
	}
	compact := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			if r == '−' {
				return '-'
			}
			return r
		}, s)
	}
	if strings.TrimSuffix(compact(a.Problem), "=") != e.problem {
		return "problem"
	}
	if compact(a.Answer) != answer {
		return "answer"
	}
	if compact(a.KeyFacts) != e.problem+"="+e.correct {
		return "calculation"
	}
	if a.Verdict != verdict {
		return "verdict"
	}
	return ""
}

// The same four submissions drive the offline adapter test and the
// separately gated live check. The last one reuses the wrong-answer photo.
func (e exercise) run(t *testing.T, v *Vision, record func(string, Analysis)) {
	t.Helper()
	s := openTasks(t, t.TempDir())
	var prev Task
	for _, step := range []struct{ name, answer, verdict string }{
		{"clear", e.correct, VerdictCorrect},
		{"obscured", e.correct, VerdictInsufficient},
		{"wrong", e.wrong, VerdictIncorrect},
		{"oral", e.correct, VerdictCorrect},
	} {
		req := Submission{TaskID: e.name, RequestID: step.name, Base: prev.Ref}
		if step.name == "oral" {
			req = revision(prev.Ref, step.name, OralAnswer, "我改成"+step.answer+"了")
		} else {
			req.Photo = e.photo(t, step.answer, step.name == "obscured")
		}
		task := acceptTask(t, s, family, req)
		if task.PhotoID == "" || (task.PhotoID == prev.PhotoID) != (step.name == "oral") {
			t.Fatal("unexpected photo change")
		}
		a, err := v.AnalyzeStored(t.Context(), s, family, task.Ref)
		if err != nil {
			t.Fatalf("%s: analysis failed: %v", step.name, err)
		}
		if record != nil {
			record(step.name, a)
		}
		if stage := e.review(a, step.answer, step.verdict); stage != "" {
			t.Errorf("%s: review %s", step.name, stage)
		}
		if err := s.Complete(family, task.Ref, a, nil); err != nil {
			t.Fatal(err)
		}
		saved, err := s.Current(family)
		status := Ready
		if a.Verdict == VerdictInsufficient {
			status = Retake
		}
		if err != nil || saved.Ref != task.Ref || saved.Analysis != a || saved.Status != status {
			t.Fatalf("%s: unexpected stored result", step.name)
		}
		prev = saved
	}
}

func TestGradingSeries(t *testing.T) {
	for _, e := range exercises {
		t.Run(e.name, func(t *testing.T) {
			v, err := NewVision("wss://"+testWorkspace, testVisionKey)
			if err != nil {
				t.Fatal(err)
			}
			// Match by the actual JPEG and user material, never just by call order.
			type key struct{ image, text string }
			responses := map[key]string{}
			add := func(written, answer, comparison, verdict string, obscured, oral bool) {
				jpeg, err := NormalizePhoto(e.photo(t, written, obscured))
				if err != nil {
					t.Fatal(err)
				}
				k := key{"data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg), "请检查这道题。"}
				if oral {
					k.text = `{"oral_answer":"我改成` + answer + `了","question":""}`
				}
				a := Analysis{Problem: e.problem, Answer: answer, KeyFacts: e.problem + "=" + e.correct, Reason: "比较计算结果", Hint: "检查个位", Verdict: verdict}
				if obscured {
					a = Analysis{Verdict: verdict, Reason: "有数字看不清", Clarification: "第二个数是多少？"}
				}
				content, err := json.Marshal(struct {
					Analysis
					Comparison string `json:"comparison"`
				}{a, comparison})
				if err != nil {
					t.Fatal(err)
				}
				if _, dup := responses[k]; dup {
					t.Fatal("indistinguishable cases")
				}
				responses[k] = visionBody(string(content))
			}
			add(e.correct, e.correct, "match", VerdictCorrect, false, false)
			add(e.correct, e.correct, "unknown", VerdictInsufficient, true, false)
			add(e.wrong, e.wrong, "mismatch", VerdictIncorrect, false, false)
			add(e.wrong, e.correct, "match", VerdictCorrect, false, true)
			v.client.Transport = visionTransport(func(req *http.Request) (*http.Response, error) {
				var body struct {
					Messages []struct{ Content json.RawMessage }
				}
				var parts []struct {
					Text  string
					Image struct{ URL string } `json:"image_url"`
				}
				if json.NewDecoder(req.Body).Decode(&body) != nil || len(body.Messages) != 2 || json.Unmarshal(body.Messages[1].Content, &parts) != nil || len(parts) != 2 {
					t.Fatal("invalid vision request")
				}
				k := key{parts[0].Image.URL, parts[1].Text}
				response, ok := responses[k]
				if !ok {
					t.Fatal("unexpected or repeated image/answer pair")
				}
				delete(responses, k)
				return visionResponse(http.StatusOK, response), nil
			})
			e.run(t, v, nil)
			if len(responses) != 0 {
				t.Fatal("missing cases")
			}
		})
	}
}
