package submission

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeHeaderAcceptsAndTrims(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"Importance", "High", "High"},
		{"X-Priority", " 1 (Highest)\t", "1 (Highest)"},
		{"X-MSMail-Priority", "High", "High"},
		{"x-custom-id", "a b\tc", "a b\tc"},
		{"X-Tag_Name", "v", "v"},
		{"Content-Language", "en", "en"},
		{"Precedence", "bulk", "bulk"},
		{"BIMI-Selector", "default", "default"},
		{"ARCHIVED-AT", "<https://example.com/a>", "<https://example.com/a>"},
		{"X-PMX", "1", "1"},
		{"X-ThinpostFoo", "1", "1"},
		{"X-Auto-Response-Suppress", "All", "All"},
		{"X-Entity-Ref-ID", "abc", "abc"},
		{"Disposition-Notification-To", "a@example.com", "a@example.com"},
		{"X-SES-Message-Tags", "a=b", "a=b"},
		{"=?encoded?= value", "", ""},
	} {
		h, err := NormalizeHeader(tc.name, tc.value)
		if tc.want == "" {
			if err == nil {
				t.Fatal("accepted a bad name or empty value")
			}
			continue
		}
		if err != nil || h.Name != tc.name || h.Value != tc.want {
			t.Fatal("rejected or changed a valid header", tc.name, err)
		}
	}
}

func TestNormalizeHeaderRejections(t *testing.T) {
	for name, tc := range map[string]struct{ name, value string }{
		"empty name":       {"", "v"},
		"name colon":       {"X-A:B", "v"},
		"name semicolon":   {"X-A;B", "v"},
		"name space":       {"X A", "v"},
		"name non-ascii":   {"X-é", "v"},
		"name 65 bytes":    {strings.Repeat("a", 65), "v"},
		"value CR":         {"X-A", "a\rb"},
		"value LF":         {"X-A", "a\nb"},
		"value NUL":        {"X-A", "a\x00b"},
		"value DEL":        {"X-A", "a\x7fb"},
		"value 8-bit":      {"X-A", "café"},
		"value empty":      {"X-A", ""},
		"value blank":      {"X-A", " \t "},
		"line over 998":    {"X-A", strings.Repeat("a", 998)},
		"value over input": {"X-A", strings.Repeat("a", 2000)},
	} {
		if _, err := NormalizeHeader(tc.name, tc.value); err == nil || !errors.Is(err, ErrInvalidMessage) {
			t.Fatal(name, "accepted or not ErrInvalidMessage", err)
		}
	}
	if _, err := NormalizeHeader(strings.Repeat("a", 64), strings.Repeat("v", 998-66)); err != nil {
		t.Fatal("name 64 and exact 998-byte line rejected", err)
	}
	if _, err := NormalizeHeader(strings.Repeat("a", 64), strings.Repeat("v", 998-65)); err == nil {
		t.Fatal("999-byte line accepted")
	}
}

func TestReservedHeaders(t *testing.T) {
	reserved := []string{
		"From", "Sender", "To", "Cc", "Bcc", "Subject", "Date", "MIME-Version", "Message-ID",
		"Reply-To", "In-Reply-To", "References", "List-Unsubscribe", "List-Unsubscribe-Post",
		"Return-Path", "Received", "Received-SPF", "Authentication-Results", "DKIM-Signature",
		"DomainKey-Signature", "Delivered-To", "Errors-To", "Return-Receipt-To", "TLS-Required",
		"X-SMTPAPI", "CFBL-Address", "CFBL-Feedback-ID", "BIMI-Location", "BIMI-Indicator", "DomainKey-Status",
		"Content-Type", "Content-Transfer-Encoding", "Content-Disposition", "Content-ID", "Content-",
		"ARC-Seal", "ARC-Message-Signature", "Resent-From", "Resent-Bcc",
		"X-Thinpost-Hold", "X-Thinpost-Track-Opens", "X-PM-Tag", "X-PM-Metadata-a", "X-PM-Message-Stream",
		"X-SG-EID", "X-Mailgun-Require-TLS", "X-Mailgun-Variables",
		"X-MS-Exchange-Organization-AuthAs", "X-MS-Exchange-Forest-Foo",
	}
	for _, name := range reserved {
		for _, variant := range []string{name, strings.ToUpper(name), strings.ToLower(name)} {
			entry, ok := ReservedHeader(variant)
			if !ok || entry == "" {
				t.Fatal("not reserved", variant)
			}
			_, err := NormalizeHeader(variant, "v")
			var h *HeaderError
			if !errors.As(err, &h) || h.Message != "reserved header: "+entry || !errors.Is(err, ErrInvalidMessage) {
				t.Fatal("wrong error for", variant, err)
			}
		}
	}
	for _, name := range []string{
		"Content-Language", "content-language", "ARCHIVED-AT", "X-PMX", "X-PM", "X-ThinpostFoo", "X-Thinpost", "X-SGX", "X-Mailgun",
		"X-MailgunFoo", "Resent", "ARC", "Content", "Importance", "Priority", "X-Priority", "X-MSMail-Priority",
		"Precedence", "Auto-Submitted", "X-Auto-Response-Suppress", "List-Id", "List-Help", "List-Subscribe", "List-Post",
		"List-Owner", "List-Archive", "Feedback-ID", "X-Entity-Ref-ID", "X-Mailer", "User-Agent", "Organization",
		"Comments", "Keywords", "Thread-Topic", "Thread-Index", "Disposition-Notification-To", "Mail-Reply-To",
		"Mail-Followup-To", "Require-Recipient-Valid-Since", "MT-Priority", "Autocrypt", "X-SES-Tag", "X-MC-Tags",
		"BIMI-Selector", "X-MS-Exchange-Other", "X-MS-Exchange-Organization", "Delivered-To-Not",
	} {
		if entry, ok := ReservedHeader(name); ok {
			t.Fatal("reserved by mistake", name, entry)
		}
	}
	// A non-ASCII name never matches by Unicode case folding.
	if _, ok := ReservedHeader("Fȓom"); ok {
		t.Fatal("unicode name matched")
	}
}

func TestCanonicalHeadersAndPolicy(t *testing.T) {
	in := []Header{{"X-b", "2"}, {"Importance", "High"}, {"X-Priority", "1"}, {"x-a", "1"}}
	got := CanonicalHeaders(in)
	want := []Header{{"Importance", "High"}, {"x-a", "1"}, {"X-b", "2"}, {"X-Priority", "1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("not sorted by lowercase name")
	}
	if CanonicalHeaders(nil) != nil || CanonicalHeaders([]Header{}) != nil {
		t.Fatal("empty is not nil")
	}
	if _, err := NormalizeHeader("X-PM-ZQXV", "v"); err == nil || strings.Contains(err.Error(), "ZQXV") {
		t.Fatal("reserved error echoes request input", err)
	}
	m := validMessage()
	m.Headers = want
	if m.Validate() != nil || CheckHeaderPolicy(m) != nil {
		t.Fatal("canonical headers refused")
	}
	// Admission policy: duplicates, empty values, reserved names.
	for name, headers := range map[string][]Header{
		"duplicate":      {{"X-a", "1"}, {"x-A", "2"}},
		"unsorted":       {{"X-b", "1"}, {"X-a", "1"}},
		"empty value":    {{"X-a", ""}},
		"reserved":       {{"X-PM-Tag", "t"}},
		"policy content": {{"Content-Type", "x"}},
	} {
		m.Headers = headers
		if err := CheckHeaderPolicy(m); !errors.Is(err, ErrInvalidMessage) {
			t.Fatal(name, "passed admission policy", err)
		}
	}
	// Read-time check: unsorted, untrimmed, bad bytes and written names fail.
	for name, headers := range map[string][]Header{
		"unsorted":  {{"X-b", "1"}, {"X-a", "1"}},
		"untrimmed": {{"X-a", " 1"}},
		"trailing":  {{"X-a", "1\t"}},
		"CRLF":      {{"X-a", "1\r\nBcc: x"}},
		"written":   {{"Subject", "x"}},
		"content":   {{"Content-Type", "x"}},
		"bad name":  {{"X a", "1"}},
	} {
		if err := ValidateHeaders(headers); !errors.Is(err, ErrInvalidMessage) {
			t.Fatal(name, "passed read-time validation", err)
		}
	}
	// Duplicates and empty values are policy, not read-time: stored sources
	// that carry them (never written by Accept) still decode.
	if ValidateHeaders([]Header{{"X-a", "1"}, {"X-A", "2"}, {"X-c", ""}}) != nil {
		t.Fatal("read-time validation applies admission policy")
	}
}

func TestReadTimeValidationIgnoresPolicyReservations(t *testing.T) {
	// X-PM-Tag, Sender and Delivered-To are policy-reserved but render safely,
	// so an already stored message that carries them must still validate.
	m := validMessage()
	m.Headers = []Header{{"Delivered-To", "x"}, {"Sender", "a@example.com"}, {"X-PM-Tag", "t"}}
	if err := m.Validate(); err != nil {
		t.Fatal("read-time validation refused a policy-reserved name", err)
	}
	if err := CheckHeaderPolicy(m); err == nil {
		t.Fatal("admission accepted a policy-reserved name")
	}
}

func TestHeaderLimits(t *testing.T) {
	make50 := func(n, nameLen int) []Header {
		out := make([]Header, n)
		for i := range out {
			name := fmt.Sprintf("X%0*d", nameLen-1, i)
			out[i] = Header{Name: name, Value: "v"}
		}
		return out
	}
	if err := ValidateHeaders(make50(50, 8)); err != nil {
		t.Fatal("50 headers refused", err)
	}
	if err := ValidateHeaders(make50(51, 8)); !errors.Is(err, ErrInvalidMessage) {
		t.Fatal("51 headers accepted", err)
	}
	// Name budget: sum(len+1) <= 768. 48 names of 15 bytes = 768.
	if err := ValidateHeaders(make50(48, 15)); err != nil {
		t.Fatal("name budget boundary refused", err)
	}
	if err := ValidateHeaders(make50(49, 15)); !errors.Is(err, ErrInvalidMessage) {
		t.Fatal("name budget exceeded accepted", err)
	}
	// Total bytes: sum(name+2+value+2) <= 16 KiB. 32 headers of 512 bytes.
	big := func(n, total int) []Header {
		out := make([]Header, n)
		for i := range out {
			out[i] = Header{Name: fmt.Sprintf("X%02d", i), Value: strings.Repeat("v", total-4-3)}
		}
		return out
	}
	if err := ValidateHeaders(big(32, 512)); err != nil {
		t.Fatal("16 KiB boundary refused", err)
	}
	if err := ValidateHeaders(append(big(32, 512), Header{"Y", "v"})); !errors.Is(err, ErrInvalidMessage) {
		t.Fatal("over 16 KiB accepted", err)
	}
}

func TestHeaderRedaction(t *testing.T) {
	h := Header{Name: "X-ZQXV-Name", Value: "ZQXV-secret"}
	m := validMessage()
	m.Headers = []Header{h}
	for _, out := range []string{fmt.Sprint(h), fmt.Sprintf("%v %+v %#v %s", h, h, h, h), fmt.Sprintf("%v %+v %#v", m, m, m), fmt.Sprint(m.Headers)} {
		if strings.Contains(out, "ZQXV") {
			t.Fatal("header formatted with its content")
		}
	}
}
