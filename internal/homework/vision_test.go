package homework

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

const (
	testWorkspace = "study-1.cn-beijing.maas.aliyuncs.com"
	testVisionKey = "private-test-key"
)

type visionTransport func(*http.Request) (*http.Response, error)

func (f visionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return f(req)
}

func visionPhoto(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func visionResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func visionBody(content string) string {
	b, _ := json.Marshal(content)
	return fmt.Sprintf(`{"id":"test","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%s}}]}`, b)
}

func TestNewVisionRejectsUntrustedConfig(t *testing.T) {
	for _, endpoint := range []string{
		"", "invalid", "wss://%zz", "ws://" + testWorkspace, "https://" + testWorkspace,
		"wss://private@" + testWorkspace, "wss://" + testWorkspace + ":8443",
		"wss://" + testWorkspace + ".example", "wss://dashscope.aliyuncs.com.example",
		"wss://cn-beijing.maas.aliyuncs.com", "wss://.cn-beijing.maas.aliyuncs.com",
		"wss://a." + testWorkspace, "wss://-a.cn-beijing.maas.aliyuncs.com",
		"wss://dashscope-intl.aliyuncs.com", "wss://127.0.0.1/",
	} {
		if v, err := NewVision(endpoint, testVisionKey); v != nil || err != ErrVisionConfig {
			t.Errorf("accepted untrusted URL %q or returned raw error: %v", endpoint, err)
		}
	}
	for _, key := range []string{"", " ", "private\r\nother: header"} {
		if v, err := NewVision("wss://"+testWorkspace, key); v != nil || err != ErrVisionConfig {
			t.Error("bad API key did not return a fixed config error")
		}
	}
}

func TestVisionRequest(t *testing.T) {
	photo := visionPhoto(t)
	jpeg, err := NormalizePhoto(photo)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ host, question string }{
		{testWorkspace, "帮我检查这一题。"},
		{"dashscope.aliyuncs.com", ""},
	} {
		t.Run(tc.host, func(t *testing.T) {
			v, err := NewVision("wss://"+tc.host+"/api-ws/v1/realtime?model=private", testVisionKey)
			if err != nil {
				t.Fatal(err)
			}
			if v.client.Timeout <= 0 {
				t.Fatal("request must have a deadline even without a caller deadline")
			}
			calls := 0
			v.client.Transport = visionTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.String() != "https://"+tc.host+"/compatible-mode/v1/chat/completions" ||
					req.Method != "POST" || req.Header.Get("Authorization") != "Bearer "+testVisionKey ||
					req.Header.Get("Content-Type") != "application/json" {
					t.Fatal("incorrect target or headers")
				}
				var body struct {
					Model    string
					Stream   *bool
					Thinking *bool `json:"enable_thinking"`
					Tools    json.RawMessage
					Format   struct{ Type string } `json:"response_format"`
					Messages []struct {
						Role    string
						Content json.RawMessage
					}
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if req.GetBody != nil {
					t.Fatal("transport can replay the consumed photo POST")
				}
				if body.Model != "qwen3-vl-plus" || body.Stream == nil || *body.Stream || body.Thinking == nil ||
					*body.Thinking || body.Tools != nil || body.Format.Type != "json_object" {
					t.Fatal("expected one non-streaming JSON request with no thinking or tools")
				}
				var system string
				var parts []struct {
					Type, Text string
					Image      struct{ URL string } `json:"image_url"`
				}
				if len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[1].Role != "user" ||
					json.Unmarshal(body.Messages[0].Content, &system) != nil || !strings.Contains(system, `"key_facts":"`) ||
					json.Unmarshal(body.Messages[1].Content, &parts) != nil || len(parts) != 2 ||
					parts[0].Type != "image_url" || parts[0].Image.URL != "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(jpeg) ||
					parts[1].Type != "text" || parts[1].Text == "" || !strings.Contains(parts[1].Text, tc.question) {
					t.Fatal("expected a system instruction and the normalized JPEG with a study request")
				}
				facts, comparison, verdict := strings.Index(system, `"key_facts":`), strings.Index(system, `"comparison":`), strings.Index(system, `"verdict":`)
				if facts < 0 || comparison < facts || verdict < comparison || !strings.Contains(system, "独立核算") ||
					!strings.Contains(system, "mismatch 对应 incorrect") || strings.Contains(system, "口述") {
					t.Error("photo must require an independent calculation and comparison before the verdict without oral material")
				}
				return visionResponse(200, visionBody(correctPaper)), nil
			})
			got, err := v.Analyze(t.Context(), photo, tc.question)
			want, _ := parseAnalysis(correctPaper)
			if err != nil || got != want || calls != 1 {
				t.Errorf("expected one valid result, got %+v, %v, calls=%d", got, err, calls)
			}
		})
	}
}

func TestVisionResponseFields(t *testing.T) {
	valid := visionBody(correctPaper)
	replace := func(name, fields string) string {
		return strings.Replace(valid, name, fields+name, 1)
	}
	for name, data := range map[string]string{
		"choices":  replace(`"choices":`, `"choices":[],`),
		"error":    replace(`"choices":`, `"error":{},"Error":null,`),
		"finish":   replace(`"finish_reason":`, `"finish_reason":"length",`),
		"case":     replace(`"finish_reason":`, `"FINISH_REASON":"length",`),
		"message":  replace(`"message":`, `"Message":{"role":"user"},`),
		"role":     replace(`"role":`, `"role":"user",`),
		"content":  replace(`"content":`, `"content":"discarded",`),
		"escaped":  replace(`"content":`, `"\u0043ontent":"discarded",`),
		"refusal":  replace(`"content":`, `"refusal":"denied","refusal":"",`),
		"tools":    replace(`"content":`, `"tool_calls":[{}],"tool_calls":[],`),
		"function": replace(`"content":`, `"function_call":{},"function_call":null,`),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := parseVisionResponse([]byte(data)); got != (Analysis{}) || err != ErrInvalidAnalysis {
				t.Fatal("conflicting provider fields must not return a judgment")
			}
		})
	}
	t.Run("metadata", func(t *testing.T) {
		data := replace(`"choices":`, `"usage":{"choices":[],"total_tokens":120},`)
		data = strings.Replace(data, `"message":`, `"index":0,"message":`, 1)
		data = strings.Replace(data, `"role":`, `"annotations":[{"content":"extra"}],"role":`, 1)
		got, err := parseVisionResponse([]byte(data))
		want, _ := parseAnalysis(correctPaper)
		if err != nil || got != want {
			t.Fatal("unexpected rejection of unrelated provider metadata")
		}
	})
}

func TestVisionInvalidInputNeverSent(t *testing.T) {
	v, err := NewVision("wss://"+testWorkspace, testVisionKey)
	if err != nil {
		t.Fatal(err)
	}
	v.client.Transport = visionTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected remote call")
		return nil, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	photo := visionPhoto(t)
	for _, tc := range []struct {
		ctx      context.Context
		photo    []byte
		question string
		want     error
	}{
		{t.Context(), []byte("private"), "", errInvalidPhoto},
		{t.Context(), photo, strings.Repeat("字", 1025), ErrInvalidQuestion},
		{t.Context(), photo, "\xff", ErrInvalidQuestion},
		{ctx, photo, "", context.Canceled},
	} {
		if got, err := v.Analyze(tc.ctx, tc.photo, tc.question); err != tc.want || got != (Analysis{}) {
			t.Errorf("expected no result and %v, got %+v, %v", tc.want, got, err)
		}
	}
}

func TestVisionFailureNoRetry(t *testing.T) {
	photo := visionPhoto(t)
	valid := visionBody(correctPaper)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"empty", 200, "", ErrInvalidAnalysis},
		{"no_choices", 200, "{}", ErrInvalidAnalysis},
		{"malformed", 200, "private", ErrInvalidAnalysis},
		{"bad_content", 200, visionBody("private"), ErrInvalidAnalysis},
		{"invisible_answer", 200, visionBody(strings.Replace(correctPaper, "24 ÷ 4 = 6", "\u200b", 1)), ErrInvalidAnalysis},
		{"unpaired_surrogate", 200, visionBody(strings.Replace(correctPaper, "24 ÷ 4 = 6", `2\udc004`, 1)), ErrInvalidAnalysis},
		{"trailing", 200, valid + "{}", ErrInvalidAnalysis},
		{"excessive", 200, valid + strings.Repeat(" ", 64<<10), ErrInvalidAnalysis},
		{"truncated", 200, strings.Replace(valid, `"stop"`, `"length"`, 1), ErrInvalidAnalysis},
		{"tool_calls", 200, strings.Replace(valid, `"content":`, `"tool_calls":[{}],"content":`, 1), ErrInvalidAnalysis},
		{"wrong_role", 200, strings.Replace(valid, "assistant", "user", 1), ErrInvalidAnalysis},
		{"redirect", 307, "", ErrVisionFailed},
		{"http_error", 429, "private", ErrVisionFailed},
		{"accepted", 202, valid, ErrVisionUnknown},
		{"bad_gateway", 502, valid, ErrVisionUnknown},
		{"gateway_timeout", 504, valid, ErrVisionUnknown},
		{"timeout", 0, "", context.DeadlineExceeded},
		{"connection", 0, "", ErrVisionUnknown},
		{"read_error", 200, "", ErrVisionUnknown},
		{"cancel_during_request", 200, valid, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := NewVision("wss://"+testWorkspace, testVisionKey)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			v.client.Transport = visionTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					t.Fatal("unexpected second submission")
				}
				resp := visionResponse(tc.status, tc.body)
				switch tc.name {
				case "redirect":
					resp.Header.Set("Location", "https://example.invalid/")
				case "connection":
					return nil, errors.New("private network detail")
				case "read_error":
					resp.Body = io.NopCloser(iotest.ErrReader(errors.New("private detail")))
				case "timeout":
					return nil, context.DeadlineExceeded
				case "cancel_during_request":
					cancel()
					if req.Context().Err() != context.Canceled {
						t.Fatal("caller context was not propagated")
					}
				}
				return resp, nil
			})
			if got, err := v.Analyze(ctx, photo, "private question"); err != tc.want || got != (Analysis{}) || calls != 1 {
				t.Fatalf("expected one call, no result and %v, got calls=%d, %+v, %v", tc.want, calls, got, err)
			}
		})
	}
}

func TestVisionUsesStoredJPEGOnce(t *testing.T) {
	s := openTasks(t, t.TempDir())
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 70, 47))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 11)
	}
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	task, jpg, err := s.Accept(family, Submission{TaskID: "task", RequestID: "request", Photo: buf.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVision("wss://"+testWorkspace, testVisionKey)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	v.client.Transport = visionTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		raw, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(jpg))) || !bytes.Contains(raw, []byte("请检查这道题。")) {
			t.Error("expected byte-identical JPEG and default question")
		}
		return visionResponse(200, visionBody(correctPaper)), nil
	})
	if _, err := v.AnalyzeStored(t.Context(), s, family, task.Ref); err != nil || calls != 1 {
		t.Fatal("missing analysis", err)
	}
	if err := s.Cancel(family, task.Ref); err != nil {
		t.Fatal(err)
	}
	if _, err := v.AnalyzeStored(t.Context(), s, family, task.Ref); !errors.Is(err, ErrStale) || calls != 1 {
		t.Fatal("analyzed canceled photo", err)
	}
}
