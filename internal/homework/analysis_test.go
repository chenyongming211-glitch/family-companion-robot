package homework

import (
	"encoding/json"
	"strings"
	"testing"
)

const correctPaper = `{"problem":"24 支铅笔平均分给 4 组，每组几支？","answer":"24 ÷ 4 = 6","key_facts":"总数 24 支，4 组，各 6 支","reason":"6 × 4 = 24，符合平均分。","comparison":"match","hint":"答对了！能说说 4 代表什么吗？","clarification":"","verdict":"correct"}`

func TestAnalysisVerdicts(t *testing.T) {
	const problem = "24 支铅笔平均分给 4 组，每组几支？"
	for _, tc := range []struct {
		comparison string
		want       Analysis
	}{
		{"match", Analysis{problem, "24 ÷ 4 = 6", VerdictCorrect, "总数 24 支，4 组，各 6 支", "6 × 4 = 24，符合平均分。", "答对了！能说说 4 代表什么吗？", ""}},
		{"mismatch", Analysis{problem, "24 × 4 = 96", VerdictIncorrect, "总数 24 支，4 组", "乘法把总数当成了每组支数。", "24 是一共的支数，还是每组的支数？", ""}},
		{"mismatch", Analysis{problem, "24 ÷ 4 = 5", VerdictIncorrect, "24 ÷ 4 = 6", "用 5 × 4 验算只得 20。", "列式对了，能乘回去验算吗？", ""}},
		{"partial", Analysis{problem, "24 ÷ 4 = 6 元", VerdictPartial, "每组 6 支", "计算正确，单位不符。", "看看题目问的是哪种东西？", ""}},
		{"unanswered", Analysis{problem, "", VerdictUnanswered, "总数 24 支，4 组", "作答区空白。", "可以试着画 4 个圈来分一分。", ""}},
		{"unknown", Analysis{"24 支铅笔平均分给…组", "24 × 4 = 96", VerdictInsufficient, "总数 24 支", "组数被遮挡。", "", "请补拍题干里要分给几组的部分，好吗？"}},
		{"unknown", Analysis{"", "", VerdictInsufficient, "", "整张照片模糊。", "", "能对焦后重新拍完整的一道题吗？"}},
	} {
		want := tc.want
		content, err := json.Marshal(struct {
			Analysis
			Comparison string `json:"comparison"`
		}{want, tc.comparison})
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseAnalysis(string(content))
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v, want %+v", want.Verdict, got, err, want)
		}
	}
}

func TestAnalysisPreservesReadableText(t *testing.T) {
	content := strings.NewReplacer(
		"24 ÷ 4 = 6", `  \ud835\udfd4  `,
		"总数 24 支，4 组，各 6 支", "≤",
		"答对了！能说说 4 代表什么吗？", `e\u0301\n再看\u200b一遍`,
	).Replace(correctPaper)
	got, err := parseAnalysis(content)
	if err != nil || got.Answer != "𝟔" || got.KeyFacts != "≤" || got.Hint != "e\u0301\n再看\u200b一遍" {
		t.Fatalf("readable text changed: %+v, %v", got, err)
	}
}

func TestAnalysisKeyFactsList(t *testing.T) {
	withFacts := func(jsonFacts string) string {
		return strings.Replace(correctPaper, `"总数 24 支，4 组，各 6 支"`, jsonFacts, 1)
	}
	content := withFacts(`["总铅笔数为24支"," 平均\u200b分给4组 ","学生写出算式24÷4=6并标注单位‘支’"]`)
	got, err := parseAnalysis(content)
	if err != nil || got.KeyFacts != "总铅笔数为24支；平均\u200b分给4组；学生写出算式24÷4=6并标注单位‘支’" {
		t.Fatalf("expected key facts in order, got %q, %v", got.KeyFacts, err)
	}
	for name, content := range map[string]string{
		"empty":           withFacts("[]"),
		"blank":           withFacts(`["24 支", "　"]`),
		"invisible":       withFacts(`["\u200b", "\u200e"]`),
		"invisible_item":  withFacts(`["24 支", "\u200b"]`),
		"null":            withFacts(`["24 支", null]`),
		"number":          withFacts(`["24 支", 4]`),
		"nested":          withFacts(`["24 支", ["4 组"]]`),
		"object":          withFacts(`[{"count":24}]`),
		"other_field":     strings.Replace(correctPaper, `"24 ÷ 4 = 6"`, `["24 ÷ 4 = 6"]`, 1),
		"combined_length": withFacts(`["` + strings.Repeat("字", 512) + `","` + strings.Repeat("字", 512) + `"]`),
		"too_many":        withFacts(`["项"` + strings.Repeat(`,"项"`, 32) + `]`),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := parseAnalysis(content); err != ErrInvalidAnalysis || got != (Analysis{}) {
				t.Fatalf("want no result and a fixed error, got %+v, %v", got, err)
			}
		})
	}
}

func TestAnalysisRejectsIncompleteOrConflictingJudgment(t *testing.T) {
	replace := func(old, new string) string {
		return strings.Replace(correctPaper, old, new, 1)
	}
	insufficient := strings.NewReplacer(`"correct"`, `"insufficient"`, `"match"`, `"unknown"`, "答对了！能说说 4 代表什么吗？", "").Replace(correctPaper)
	for name, content := range map[string]string{
		"empty":                          "",
		"unparseable":                    "private reply",
		"truncated":                      correctPaper[:len(correctPaper)-1],
		"trailing":                       correctPaper + "{}",
		"unexpected_field":               replace(`"answer":`, `"tool":"play","answer":`),
		"unknown_verdict":                replace("correct", "probably"),
		"duplicate_verdict":              replace(`"correct"`, `"insufficient","verdict":"correct"`),
		"missing_field":                  replace(`,"clarification":""`, ""),
		"null_field":                     replace(`"clarification":""`, `"clarification":null`),
		"excessive":                      replace("答对了", strings.Repeat("字", 1025)),
		"invalid_utf8":                   replace("答对了", "\xff"),
		"invisible_problem":              replace("24 支铅笔平均分给 4 组，每组几支？", "\u200e"),
		"invisible_answer":               replace("24 ÷ 4 = 6", "\u200b"),
		"invisible_key_facts":            replace("总数 24 支，4 组，各 6 支", "\ufeff"),
		"control_reason":                 replace("6 × 4 = 24，符合平均分。", `\u0000`),
		"invisible_hint":                 replace("答对了！能说说 4 代表什么吗？", "\u200b　\u2060"),
		"invisible_question":             strings.Replace(insufficient, `"clarification":""`, `"clarification":"\u200b"`, 1),
		"replacement_in_answer":          replace("24 ÷ 4 = 6", "2\ufffd4"),
		"unpaired_surrogate":             replace("24 ÷ 4 = 6", `2\ud8004`),
		"no_problem":                     replace("24 支铅笔平均分给 4 组，每组几支？", "　"),
		"no_answer":                      replace("24 ÷ 4 = 6", ""),
		"no_key_facts":                   replace("总数 24 支，4 组，各 6 支", ""),
		"no_reason":                      replace("6 × 4 = 24，符合平均分。", ""),
		"no_hint":                        replace("答对了！能说说 4 代表什么吗？", ""),
		"needs_clarification_but_graded": replace(`"clarification":""`, `"clarification":"请补拍看不清的组数。"`),
		"insufficient_without_question":  insufficient,
		"insufficient_with_grading_hint": strings.Replace(insufficient, `"hint":"","clarification":""`, `"hint":"答对了！","clarification":"请补拍组数。"`, 1),
		"unanswered_with_answer":         strings.NewReplacer(`"correct"`, `"unanswered"`, `"match"`, `"unanswered"`).Replace(correctPaper),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := parseAnalysis(content); err != ErrInvalidAnalysis || got != (Analysis{}) {
				t.Fatalf("want no result and a fixed error, got %+v, %v", got, err)
			}
		})
	}
}
