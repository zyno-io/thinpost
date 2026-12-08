package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/zyno-io/thinpost/internal/submission"
)

var priorityTrio = [][2]string{{"Importance", "High"}, {"X-Priority", "1"}, {"X-MSMail-Priority", "High"}}

var wantPriorityTrio = []submission.Header{{Name: "Importance", Value: "High"}, {Name: "X-MSMail-Priority", Value: "High"}, {Name: "X-Priority", Value: "1"}}

func okStatus(w *httptest.ResponseRecorder) bool { return w.Code >= 200 && w.Code < 300 }

func TestCustomHeadersAcceptedEveryAdapter(t *testing.T) {
	for _, provider := range unsubscribeProviders {
		t.Run(provider, func(t *testing.T) {
			w, f := sendUnsubscribe(provider, priorityTrio)
			if !okStatus(w) || len(f.requests) != 1 || !reflect.DeepEqual(f.requests[0].Message.Headers, wantPriorityTrio) {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			// Any order, case preserved, values trimmed of SP and HTAB only.
			w, f = sendUnsubscribe(provider, [][2]string{{"x-Zeta", " \tv  w\t"}, {"X-alpha", "1"}, {"Importance", "High"}})
			want := []submission.Header{{Name: "Importance", Value: "High"}, {Name: "X-alpha", Value: "1"}, {Name: "x-Zeta", Value: "v  w"}}
			if !okStatus(w) || len(f.requests) != 1 || !reflect.DeepEqual(f.requests[0].Message.Headers, want) {
				t.Fatalf("canonical form: status %d", w.Code)
			}
			// Typed and custom headers together; typed names never land in Headers.
			w, f = sendUnsubscribe(provider, [][2]string{{"X-Priority", "1"}, {"List-Unsubscribe", "<mailto:u@example.com>"}, {"In-Reply-To", testReplyTo}, {"Content-Language", "en"}, {"Precedence", "bulk"}})
			if !okStatus(w) || len(f.requests) != 1 {
				t.Fatalf("mixed: status %d", w.Code)
			}
			m := f.requests[0].Message
			if m.ListUnsubscribe == "" || m.InReplyTo != testReplyTo || len(m.Headers) != 3 || m.Headers[0].Name != "Content-Language" || m.Headers[1].Name != "Precedence" || m.Headers[2].Name != "X-Priority" {
				t.Fatalf("mixed headers routed wrongly: %v", m.Headers)
			}
		})
	}
}

func TestCustomHeadersOrderIndependent(t *testing.T) {
	orders := [][][2]string{priorityTrio, {priorityTrio[2], priorityTrio[0], priorityTrio[1]}, {priorityTrio[1], priorityTrio[2], priorityTrio[0]}}
	for _, provider := range unsubscribeProviders {
		var first []byte
		for _, pairs := range orders {
			_, f := sendUnsubscribe(provider, pairs)
			if len(f.requests) != 1 {
				t.Fatal(provider, "not accepted")
			}
			encoded, _ := json.Marshal(f.requests[0].Message)
			if first == nil {
				first = encoded
			} else if string(first) != string(encoded) {
				t.Fatal(provider, "fingerprint depends on header order")
			}
		}
	}
}

func TestCustomHeaderRejectionsEveryAdapter(t *testing.T) {
	// 49 valid 15-byte names: 784 name bytes, over the 768-byte budget.
	var manyNames, bigValues [][2]string
	for i := 0; i < 49; i++ {
		manyNames = append(manyNames, [2]string{fmt.Sprintf("X-ZQXV-Pad-%04d", i), "v"})
	}
	// 20 values of 900 bytes: over the 16 KiB total.
	for i := 0; i < 20; i++ {
		bigValues = append(bigValues, [2]string{fmt.Sprintf("X-ZQXV-Big-%02d", i), strings.Repeat("v", 900)})
	}
	cases := []struct {
		name  string
		pairs [][2]string
		want  string
	}{
		{"reserved", [][2]string{{"X-PM-ZQXV", "1"}}, "reserved header: X-PM-*"},
		{"reserved mixed case", [][2]string{{"x-Thinpost-ZQXV", "1"}}, "reserved header: X-Thinpost-*"},
		{"reserved sender", [][2]string{{"sEnDeR", "a@example.net"}}, "reserved header: Sender"},
		{"reserved bcc", [][2]string{{"BCC", "a@example.net"}}, "reserved header: Bcc"},
		{"reserved received", [][2]string{{"Received", "from ZQXV"}}, "reserved header: Received"},
		{"reserved delivered-to", [][2]string{{"Delivered-To", "a@example.net"}}, "reserved header: Delivered-To"},
		{"reserved cfbl", [][2]string{{"CFBL-Address", "a@example.net"}}, "reserved header: CFBL-Address"},
		{"reserved exchange", [][2]string{{"X-MS-Exchange-Organization-ZQXV", "1"}}, "reserved header: X-MS-Exchange-Organization-*"},
		{"reserved content", [][2]string{{"Content-Disposition", "inline"}}, "reserved header: Content-*"},
		{"bad name", [][2]string{{"X-ZQXV bad", "1"}}, "invalid custom header"},
		{"name semicolon", [][2]string{{"X-ZQXV;a", "1"}}, "invalid custom header"},
		{"name too long", [][2]string{{"X-ZQXV" + strings.Repeat("a", 60), "1"}}, "invalid custom header"},
		{"value CRLF", [][2]string{{"X-A", "ZQXV\r\nBcc: x@example.net"}}, "invalid custom header"},
		{"value 8-bit", [][2]string{{"X-A", "ZQXV café"}}, "invalid custom header"},
		{"value NUL", [][2]string{{"X-A", "ZQXV\x00"}}, "invalid custom header"},
		{"value too long", [][2]string{{"X-A", "ZQXV" + strings.Repeat("a", 1000)}}, "invalid custom header"},
		{"empty value", [][2]string{{"X-ZQXV", ""}}, "empty custom header value"},
		{"blank value", [][2]string{{"X-ZQXV", " \t"}}, "empty custom header value"},
		{"case duplicate", [][2]string{{"X-ZQXV", "1"}, {"x-zqxv", "2"}}, "duplicate custom header"},
		{"unicode name", [][2]string{{"X-İZQXV", "1"}}, "invalid custom header"},
		{"name budget", manyNames, "custom headers too large"},
		{"total size", bigValues, "custom headers too large"},
	}
	for _, tc := range cases {
		for _, provider := range unsubscribeProviders {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				w, f := sendUnsubscribe(provider, tc.pairs)
				if w.Code != http.StatusBadRequest || len(f.requests) != 0 {
					t.Fatalf("expected 400 before acceptance, got %d with %d requests", w.Code, len(f.requests))
				}
				body := w.Body.String()
				if strings.Contains(body, "ZQXV") || strings.Contains(body, "example.net") {
					t.Fatal("rejection echoed request input:", body)
				}
				// The JSON object decoder already refuses keys that differ only in case.
				if tc.name == "case duplicate" && (provider == "resend" || provider == "sendgrid") {
					return
				}
				if !strings.Contains(body, tc.want) {
					t.Fatalf("message %q lacks %q", body, tc.want)
				}
			})
		}
	}
}

func TestCustomHeaderCountCap(t *testing.T) {
	pairs := func(n int) [][2]string {
		out := make([][2]string, n)
		for i := range out {
			out[i] = [2]string{fmt.Sprintf("X-H-%02d", i), "v"}
		}
		return out
	}
	for _, provider := range unsubscribeProviders {
		if w, f := sendUnsubscribe(provider, pairs(submission.MaxCustomHeaders)); !okStatus(w) || len(f.requests) != 1 || len(f.requests[0].Message.Headers) != submission.MaxCustomHeaders {
			t.Fatalf("%s: 50 headers: status %d", provider, w.Code)
		}
		if w, f := sendUnsubscribe(provider, pairs(submission.MaxCustomHeaders+1)); w.Code != http.StatusBadRequest || len(f.requests) != 0 || !strings.Contains(w.Body.String(), "too many custom headers") {
			t.Fatalf("%s: 51 headers: status %d %s", provider, w.Code, w.Body.String())
		}
	}
}

func TestPostmarkDropsReprojectedMessageHeaders(t *testing.T) {
	dropped := [][2]string{{"Message-ID", "<ZQXV@example.org>"}, {"mime-version", "1.0"}, {"DATE", "Thu, 01 Jan 2026 00:00:00 +0000"}, {"Content-Type", "text/plain"}, {"content-transfer-encoding", "7bit"}}
	w, f := sendUnsubscribe("postmark", append(append([][2]string{}, dropped...), priorityTrio...))
	if !okStatus(w) || len(f.requests) != 1 || !reflect.DeepEqual(f.requests[0].Message.Headers, wantPriorityTrio) {
		t.Fatalf("dropped names were stored or the request refused: %d %s", w.Code, w.Body.String())
	}
	encoded, _ := json.Marshal(f.requests[0].Message)
	for _, want := range []string{"ZQXV", "mime", "Content"} {
		if strings.Contains(strings.ToLower(string(encoded)), strings.ToLower(want)) {
			t.Fatal("dropped header reached the fingerprint form", want)
		}
	}
	// Repeated drops are fine; every other reserved name still refuses.
	if w, _ := sendUnsubscribe("postmark", [][2]string{{"Message-ID", "<a@example.org>"}, {"Message-Id", "<b@example.org>"}}); !okStatus(w) {
		t.Fatal("repeated dropped name refused")
	}
	if w, f := sendUnsubscribe("postmark", [][2]string{{"Message-ID", "<a@example.org>"}, {"Return-Path", "<a@example.org>"}}); w.Code != http.StatusBadRequest || len(f.requests) != 0 {
		t.Fatal("other reserved name accepted alongside dropped one")
	}
	// A null or missing Name or Value is still refused, even for a dropped name.
	body := `{"From":"sender@example.com","To":"to@example.net","Subject":"a","TextBody":"b","Headers":[{"Name":"Message-ID","Value":null}]}`
	if w := request(t, New(&fakeService{app: submission.App{ID: "app-a"}}), "/email", body, map[string]string{"X-Postmark-Server-Token": "valid-key"}); w.Code != http.StatusBadRequest {
		t.Fatal("null value accepted")
	}
	// No other adapter drops anything.
	for _, provider := range []string{"resend", "sendgrid", "mailgun"} {
		for _, p := range dropped {
			if w, f := sendUnsubscribe(provider, [][2]string{p}); w.Code != http.StatusBadRequest || len(f.requests) != 0 {
				t.Fatalf("%s accepted %s", provider, p[0])
			}
		}
	}
}

func TestCustomHeadersPostmarkBatchRejectsOnlyBadItem(t *testing.T) {
	f := &fakeService{app: submission.App{ID: "app-a"}}
	batch := `[{"From":"sender@example.com","To":"to@example.net","Subject":"a","TextBody":"b","Headers":[{"Name":"X-PM-Tag","Value":"ZQXV"}]},{"From":"sender@example.com","To":"to@example.net","Subject":"ok","TextBody":"b","Headers":[{"Name":"X-Priority","Value":"1"},{"Name":"Importance","Value":"High"}]}]`
	w := request(t, New(f), "/email/batch", batch, map[string]string{"X-Postmark-Server-Token": "valid-key"})
	var results []struct {
		ErrorCode int
		Message   string
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &results) != nil || len(results) != 2 || results[0].ErrorCode != 300 || results[0].Message != "reserved header: X-PM-*" || results[1].ErrorCode != 0 || len(f.requests) != 1 ||
		!reflect.DeepEqual(f.requests[0].Message.Headers, []submission.Header{{Name: "Importance", Value: "High"}, {Name: "X-Priority", Value: "1"}}) {
		t.Fatalf("batch did not isolate the bad item: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "ZQXV") {
		t.Fatal("echoed input")
	}
}

func TestCustomHeaderAcceptErrorKeepsItsMessage(t *testing.T) {
	// The service's policy check (reserved list) can differ from the adapter's
	// view during a rollout: its error must still map to 400 with its message.
	refusal := &submission.HeaderError{Message: "reserved header: X-Example-Entry"}
	f := &fakeService{app: submission.App{ID: "app-a"}, acceptErr: refusal}
	for _, provider := range unsubscribeProviders {
		path, body, contentType, headers := unsubscribeRequest(provider, priorityTrio)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		New(f).ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), refusal.Message) {
			t.Fatalf("%s: %d %s", provider, w.Code, w.Body.String())
		}
	}
}

func mailgunHeaderRequest(t *testing.T, extra url.Values) (*httptest.ResponseRecorder, *fakeService) {
	t.Helper()
	form := url.Values{"from": {"sender@example.com"}, "to": {"to@example.net"}, "subject": {"hello"}, "text": {"body"}}
	for k, v := range extra {
		form[k] = v
	}
	f := &fakeService{app: submission.App{ID: "app-a"}}
	r := httptest.NewRequest(http.MethodPost, "/v3/example.com/messages", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Authorization", "Basic YXBpOnZhbGlkLWtleQ==")
	w := httptest.NewRecorder()
	New(f).ServeHTTP(w, r)
	return w, f
}

func TestMailgunCustomHeaderFields(t *testing.T) {
	w, f := mailgunHeaderRequest(t, url.Values{"h:X-Priority": {"1"}, "h:x-custom": {"v"}})
	if !okStatus(w) || len(f.requests) != 1 || !reflect.DeepEqual(f.requests[0].Message.Headers, []submission.Header{{Name: "x-custom", Value: "v"}, {Name: "X-Priority", Value: "1"}}) {
		t.Fatalf("h: fields: %d %s", w.Code, w.Body.String())
	}
	for name, extra := range map[string]url.Values{
		"repeated":       {"h:X-ZQXV": {"1", "2"}},
		"case duplicate": {"h:X-ZQXV": {"1"}, "h:x-zqxv": {"2"}},
		"bare":           {"h:": {"1"}},
		"mailgun prefix": {"h:X-Mailgun-ZQXV": {"1"}},
		"upper prefix":   {"H:X-ZQXV": {"1"}},
		"non-utf8":       {"h:X-ZQXV": {"\xff"}},
		"reserved":       {"h:Message-ID": {"<a@example.org>"}},
	} {
		if w, f := mailgunHeaderRequest(t, extra); w.Code != http.StatusBadRequest || len(f.requests) != 0 || strings.Contains(w.Body.String(), "ZQXV") {
			t.Fatalf("%s: status %d %s", name, w.Code, w.Body.String())
		}
	}
	// Mailgun's own typed h: headers still route to typed fields.
	if w, f := mailgunHeaderRequest(t, url.Values{"h:Reply-To": {"r@example.com"}, "h:X-A": {"1"}}); !okStatus(w) || len(f.requests[0].Message.ReplyTo) != 1 || len(f.requests[0].Message.Headers) != 1 {
		t.Fatal("typed h: field mis-routed", w.Code)
	}
}

func sendGridWithPersonalizations(t *testing.T, headers string, personalizations ...string) (*httptest.ResponseRecorder, *fakeService) {
	t.Helper()
	body := `{"from":{"email":"sender@example.com"},"personalizations":[` + strings.Join(personalizations, ",") + `],"subject":"hello","content":[{"type":"text/plain","value":"body"}]`
	if headers != "" {
		body += `,"headers":` + headers
	}
	body += `}`
	f := &fakeService{app: submission.App{ID: "app-a"}}
	return request(t, New(f), "/v3/mail/send", body, map[string]string{"Authorization": "Bearer valid-key"}), f
}

func TestSendGridPersonalizationHeaders(t *testing.T) {
	// A single personalization takes the single-message path.
	w, f := sendGridWithPersonalizations(t, `{"X-Priority":"1"}`, `{"to":[{"email":"a@example.net"}],"headers":{"Importance":"High","x-own":"1"}}`)
	want := []submission.Header{{Name: "Importance", Value: "High"}, {Name: "x-own", Value: "1"}, {Name: "X-Priority", Value: "1"}}
	if !okStatus(w) || len(f.requests) != 1 || !reflect.DeepEqual(f.requests[0].Message.Headers, want) {
		t.Fatalf("single: %d %s", w.Code, w.Body.String())
	}
	// Several: each item merges the message-level pairs with its own, in a
	// fresh slice, and a personalization without headers gets only the shared ones.
	body := `{"from":{"email":"sender@example.com"},"personalizations":[{"to":[{"email":"a@example.net"}],"headers":{"X-Own":"a"}},{"to":[{"email":"b@example.net"}],"headers":{"X-Own":"b","List-Unsubscribe":"<mailto:u@example.com>"}},{"to":[{"email":"c@example.net"}]}],"subject":"hello","content":[{"type":"text/plain","value":"body"}],"headers":{"X-Shared":"s"}}`
	svc := &batchFake{fakeService: fakeService{app: submission.App{ID: "app-a"}}, receipt: submission.BatchReceipt{IDs: []string{"a", "b", "c"}}}
	if w := request(t, New(svc), "/v3/mail/send", body, map[string]string{"Authorization": "Bearer valid-key"}); !okStatus(w) || svc.batchCalls != 1 {
		t.Fatalf("batch: %d %s", w.Code, w.Body.String())
	}
	items := svc.batch.Messages
	if len(items) != 3 ||
		!reflect.DeepEqual(items[0].Headers, []submission.Header{{Name: "X-Own", Value: "a"}, {Name: "X-Shared", Value: "s"}}) ||
		!reflect.DeepEqual(items[1].Headers, []submission.Header{{Name: "X-Own", Value: "b"}, {Name: "X-Shared", Value: "s"}}) || items[1].ListUnsubscribe == "" ||
		!reflect.DeepEqual(items[2].Headers, []submission.Header{{Name: "X-Shared", Value: "s"}}) || items[0].ListUnsubscribe != "" {
		t.Fatalf("personalization headers wrong: %v", items)
	}
	items[0].Headers[0].Value = "mutated"
	if items[1].Headers[0].Value != "b" || items[2].Headers[0].Value != "s" {
		t.Fatal("personalizations share a Headers slice")
	}
	for name, tc := range map[string]struct{ headers, personalization string }{
		"name in both":        {`{"X-Dup":"1"}`, `{"to":[{"email":"a@example.net"}],"headers":{"x-dup":"2"}}`},
		"typed in both":       {`{"List-Unsubscribe":"<mailto:u@example.com>"}`, `{"to":[{"email":"a@example.net"}],"headers":{"list-unsubscribe":"<mailto:v@example.com>"}}`},
		"reserved":            {``, `{"to":[{"email":"a@example.net"}],"headers":{"X-SG-ZQXV":"1"}}`},
		"null headers":        {``, `{"to":[{"email":"a@example.net"}],"headers":null}`},
		"array headers":       {``, `{"to":[{"email":"a@example.net"}],"headers":[]}`},
		"non-string value":    {``, `{"to":[{"email":"a@example.net"}],"headers":{"X-A":1}}`},
		"combined over limit": {headerObject(30), `{"to":[{"email":"a@example.net"}],"headers":` + headerObject(30) + `}`},
		"personalization 51":  {``, `{"to":[{"email":"a@example.net"}],"headers":` + headerObject(51) + `}`},
		"duplicate typed own": {``, `{"to":[{"email":"a@example.net"}],"headers":{"Reply-To":"a@example.com","reply-to":"b@example.com"}}`},
		"reply-to alone":      {``, `{"to":[{"email":"a@example.net"}],"headers":{"Reply-To":"a@example.com"}}`},
	} {
		w, f := sendGridWithPersonalizations(t, tc.headers, tc.personalization)
		if name == "reply-to alone" {
			// Without a message-level reply_to the header alone is accepted.
			if !okStatus(w) || len(f.requests) != 1 {
				t.Fatalf("%s: %d", name, w.Code)
			}
			continue
		}
		if w.Code != http.StatusBadRequest || len(f.requests) != 0 || strings.Contains(w.Body.String(), "ZQXV") {
			t.Fatalf("%s: status %d %s", name, w.Code, w.Body.String())
		}
	}
}

func headerObject(n int) string {
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf(`"X-H-%02d":"v"`, i)
	}
	return "{" + strings.Join(items, ",") + "}"
}

func TestNativeCustomHeaders(t *testing.T) {
	body := func(headers string) string {
		return `{"from":"sender@example.com","to":["to@example.net"],"subject":"s","text":"t","headers":` + headers + `}`
	}
	f := newNativeFake()
	w := nativeRequest(t, New(f), body(`{"X-Priority":"1","Importance":"High","X-MSMail-Priority":"High","List-Unsubscribe":"<mailto:u@example.com>"}`), nativeAuth)
	if w.Code != http.StatusCreated || len(f.requests) != 1 || !reflect.DeepEqual(f.requests[0].Message.Headers, wantPriorityTrio) || f.requests[0].Message.ListUnsubscribe == "" {
		t.Fatalf("native custom headers: %d %s", w.Code, w.Body.String())
	}
	for name, headers := range map[string]string{
		"reply-to":  `{"Reply-To":"r@example.com"}`,
		"reserved":  `{"X-PM-ZQXV":"1"}`,
		"bad value": `{"X-A":"ZQXV\r\nBcc: x@example.net"}`,
		"51":        headerObject(51),
	} {
		f = newNativeFake()
		w = nativeRequest(t, New(f), body(headers), nativeAuth)
		if w.Code != http.StatusBadRequest || len(f.requests) != 0 || strings.Contains(w.Body.String(), "ZQXV") {
			t.Fatalf("native %s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestCustomHeaderBatchAcceptErrorKeepsItsMessage(t *testing.T) {
	refusal := &submission.HeaderError{Message: "reserved header: X-Example-Entry"}
	f := &batchFake{fakeService: fakeService{app: submission.App{ID: "app"}}, err: refusal}
	auth := map[string]string{"Authorization": "Bearer valid-key"}
	two := `{"to":[{"email":"a@example.net"}]},{"to":[{"email":"b@example.net"}]}`
	grid := `{"from":{"email":"sender@example.com"},"personalizations":[` + two + `],"subject":"s","content":[{"type":"text/plain","value":"b"}]}`
	for name, tc := range map[string]struct{ path, body string }{
		"resend":   {"/emails/batch", validResendBatch},
		"sendgrid": {"/v3/mail/send", grid},
	} {
		if w := request(t, New(f), tc.path, tc.body, auth); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), refusal.Message) {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}
