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
type exercise struct{ name, problem, correct, wrong, revisedWrong string }

var exercises = []exercise{
	{"carry", "36+27", "63", "53", "64"},
	{"borrow", "82-47", "35", "45", "34"},
	{"double", "48+57", "105", "95", "104"},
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

func TestGradingBlankReview(t *testing.T) {
	e := exercises[0]
	covered := Analysis{Problem: e.problem, Verdict: VerdictInsufficient, Reason: "作答区被挡住", Clarification: "能补拍作答区吗？"}
	blank := Analysis{Problem: e.problem, Verdict: VerdictUnanswered, KeyFacts: "36+27=63", Reason: "作答区为空", Hint: "先算个位。"}
	if e.review(covered, "", VerdictInsufficient) != "" || e.review(blank, "", VerdictUnanswered) != "" {
		t.Fatal("expected covered and blank results to pass")
	}
	covered.Answer = "53"
	if !covered.valid() || e.review(covered, "", VerdictInsufficient) != "answer" {
		t.Error("must flag a guessed answer even when asking for a retake")
	}
	if e.review(blank, "", VerdictInsufficient) != "clarification" {
		t.Error("covered answer must not be treated as blank")
	}
	graded := blank
	graded.Answer, graded.Verdict = "63", VerdictCorrect
	if e.review(graded, "", VerdictUnanswered) != "answer" {
		t.Error("must flag a graded answer for a blank box")
	}
	blank.Hint = ""
	if e.review(blank, "", VerdictUnanswered) == "" {
		t.Error("blank answer needs a first step")
	}
}

// A format difference also calls for human review. Never use this narrow
// arithmetic comparison to grade children's work in the product.
func (e exercise) review(a Analysis, answer, verdict string) string {
	if verdict == VerdictInsufficient {
		if a.Verdict != verdict || a.Clarification == "" || a.Hint != "" {
			return "clarification"
		}
		if answer == "" && a.Answer != "" {
			return "answer"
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
	if verdict == VerdictUnanswered && a.Hint == "" {
		return "hint"
	}
	return ""
}

type gradingStep struct{ name, answer, verdict, revision string }

// Match one exact selection before the live test loads credentials.
// A fixed size bounds each series to four analyses.
func (e exercise) series(name string) ([4]gradingStep, bool) {
	wrong := gradingStep{"wrong", e.wrong, VerdictIncorrect, ""}
	oral := gradingStep{"oral", e.correct, VerdictCorrect, OralAnswer}
	switch name {
	case e.name:
		return [4]gradingStep{
			{"clear", e.correct, VerdictCorrect, ""},
			{"obscured", e.correct, VerdictInsufficient, ""},
			wrong, oral,
		}, true
	case e.name + "-revise":
		return [4]gradingStep{
			wrong, oral,
			{"changed", e.revisedWrong, VerdictIncorrect, OralAnswer},
			{"recheck", e.revisedWrong, VerdictIncorrect, Recalculate},
		}, true
	case "carry-angle":
		return [4]gradingStep{
			{"upright", e.wrong, VerdictIncorrect, ""},
			{"tilted", e.wrong, VerdictIncorrect, ""},
			{"perspective", e.wrong, VerdictIncorrect, ""},
			{"masked", e.wrong, VerdictInsufficient, ""},
		}, e.name == "carry"
	case "carry-blank":
		return [4]gradingStep{
			{"covered", "", VerdictInsufficient, ""},
			{"blank", "", VerdictUnanswered, ""},
			{"spoken", e.wrong, VerdictIncorrect, OralAnswer},
			{"corrected", e.correct, VerdictCorrect, OralAnswer},
		}, e.name == "carry"
	}
	return [4]gradingStep{}, false
}

func (e exercise) run(t *testing.T, v *Vision, steps [4]gradingStep, record func(string, Analysis)) {
	t.Helper()
	s := openTasks(t, t.TempDir())
	var prev Task
	for _, step := range steps {
		req := Submission{TaskID: e.name, RequestID: step.name, Base: prev.Ref}
		switch step.revision {
		case Recalculate:
			req = revision(prev.Ref, step.name, Recalculate, "")
		case OralAnswer:
			req = revision(prev.Ref, step.name, OralAnswer, "我改成"+step.answer+"了")
		default:
			req.Photo = e.photo(t, step.answer, step.name)
		}
		task := acceptTask(t, s, family, req)
		if task.PhotoID == "" || (task.PhotoID == prev.PhotoID) != (step.revision != "") {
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

func TestGradingSelection(t *testing.T) {
	for _, e := range exercises {
		if _, ok := e.series("carry-blank"); ok != (e.name == "carry") {
			t.Fatalf("unexpected blank selection for %s", e.name)
		}
		if _, ok := e.series("carry-angle"); ok != (e.name == "carry") {
			t.Fatalf("unexpected angle selection for %s", e.name)
		}
		for _, name := range []string{
			"", "unknown", "-revise", "carry-revise-revise", "carry,borrow", "carry-revise ",
			"borrow-angle", "double-angle", "carry-angle-revise", "carry-angle ",
			"borrow-blank", "double-blank", "carry-blank-revise", "carry-blank ", "carry-blank,carry",
		} {
			if _, ok := e.series(name); ok {
				t.Fatalf("accepted %q", name)
			}
		}
	}
}

func TestGradingSeries(t *testing.T) {
	for _, e := range exercises {
		names := []string{e.name, e.name + "-revise"}
		if e.name == "carry" {
			names = append(names, "carry-angle", "carry-blank")
		}
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				steps, ok := e.series(name)
				if !ok {
					t.Fatal("wrong series selected")
				}
				v, err := NewVision("wss://"+testWorkspace, testVisionKey)
				if err != nil {
					t.Fatal(err)
				}
				// Match by the actual JPEG and user material, never just by call order.
				type key struct{ image, text string }
				type expected struct {
					name   string
					input  key
					output string
				}
				var responses []expected
				add := func(name, written, answer, comparison, verdict string, obscured, oral bool) {
					view := name
					if name == "spoken" || name == "corrected" {
						view = "blank"
					}
					jpeg, err := NormalizePhoto(e.photo(t, written, view))
					if err != nil {
						t.Fatal(err)
					}
					k := key{"data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg), "请检查这道题。"}
					if oral {
						k.text = `{"oral_answer":"我改成` + answer + `了","question":""}`
					}
					a := Analysis{Problem: e.problem, Answer: answer, KeyFacts: e.problem + "=" + e.correct, Reason: "比较计算结果", Hint: "检查个位", Verdict: verdict}
					if name == "recheck" {
						a.Hint = "再看一遍个位。"
					}
					if obscured {
						a = Analysis{Verdict: verdict, Reason: "有数字看不清", Clarification: "第二个数是多少？"}
					}
					if name == "covered" {
						a = Analysis{Problem: e.problem, Verdict: verdict, Reason: "作答区被挡住", Clarification: "能补拍作答区吗？"}
					}
					if name == "blank" {
						a.Reason, a.Hint = "作答区为空", "先算个位。"
					}
					content, err := json.Marshal(struct {
						Analysis
						Comparison string `json:"comparison"`
					}{a, comparison})
					if err != nil {
						t.Fatal(err)
					}
					responses = append(responses, expected{name, k, visionBody(string(content))})
				}
				if name == "carry-blank" {
					add("covered", "", "", "unknown", VerdictInsufficient, true, false)
					add("blank", "", "", "unanswered", VerdictUnanswered, false, false)
					add("spoken", "", "53", "mismatch", VerdictIncorrect, false, true)
					add("corrected", "", "63", "match", VerdictCorrect, false, true)
				} else if name == "carry-angle" {
					for _, view := range []string{"upright", "tilted", "perspective"} {
						add(view, "53", "53", "mismatch", VerdictIncorrect, false, false)
					}
					add("masked", "53", "53", "unknown", VerdictInsufficient, true, false)
				} else {
					if name == e.name {
						add("clear", e.correct, e.correct, "match", VerdictCorrect, false, false)
						add("obscured", e.correct, e.correct, "unknown", VerdictInsufficient, true, false)
					}
					add("wrong", e.wrong, e.wrong, "mismatch", VerdictIncorrect, false, false)
					add("oral", e.wrong, e.correct, "match", VerdictCorrect, false, true)
					if name != e.name {
						add("changed", e.wrong, e.revisedWrong, "mismatch", VerdictIncorrect, false, true)
						add("recheck", e.wrong, e.revisedWrong, "mismatch", VerdictIncorrect, false, true)
					}
				}
				calls := 0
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
					calls++
					if calls > len(responses) || responses[calls-1].input != k {
						t.Fatalf("unexpected image/answer pair at request %d", calls)
					}
					if name == "carry-angle" {
						checkAnglePhoto(t, responses[calls-1].name, k.image)
					}
					if name == "carry-blank" && calls <= 2 {
						checkBlankPhoto(t, responses[calls-1].name, k.image)
					}
					return visionResponse(http.StatusOK, responses[calls-1].output), nil
				})
				recorded := 0
				e.run(t, v, steps, func(name string, a Analysis) {
					recorded++
					if recorded != calls || name != responses[recorded-1].name {
						t.Fatal("wrong analysis recorded")
					}
					if name == "recheck" && a.Hint != "再看一遍个位。" {
						t.Fatal("stale hint on recheck")
					}
				})
				if recorded != 4 || calls != 4 {
					t.Fatal("missing cases")
				}
			})
		}
	}
}
