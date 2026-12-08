package submission

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func validMessage() Message {
	return Message{From: "a@example.com", To: []string{"b@example.net"}, Subject: "hello", Text: "body"}
}

func TestEnvelopeOrderKindsAndLimits(t *testing.T) {
	m := validMessage()
	m.To = []string{"t1@example.net", "t2@example.net"}
	m.Cc = []string{"c1@example.net"}
	m.Bcc = []string{"b1@example.net", "b2@example.net"}
	if got := m.Envelope(); !reflect.DeepEqual(got, []string{"t1@example.net", "t2@example.net", "c1@example.net", "b1@example.net", "b2@example.net"}) {
		t.Fatal("envelope order", got)
	}
	if got := m.RecipientKinds(); !reflect.DeepEqual(got, []string{"to", "to", "cc", "bcc", "bcc"}) {
		t.Fatal("kinds", got)
	}
	for i, want := range []string{"to", "to", "cc", "bcc", "bcc", "", ""} {
		if m.RecipientKind(i) != want {
			t.Fatal("kind at", i)
		}
	}
	if m.RecipientKind(-1) != "" || m.Validate() != nil {
		t.Fatal("negative index or valid message")
	}
	// The cap is 100 across To, Cc and Bcc together, and To is required.
	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "u" + strings.Repeat("a", i) + "@example.net"
		}
		return out
	}
	m = validMessage()
	m.To, m.Cc = many(60), many(40)
	if m.Validate() != nil {
		t.Fatal("100 recipients must be valid")
	}
	m.Bcc = []string{"x@example.net"}
	if m.Validate() == nil {
		t.Fatal("101 recipients must be invalid")
	}
	m = validMessage()
	m.To, m.Cc = nil, []string{"c@example.net"}
	if m.Validate() == nil {
		t.Fatal("a message without To must be invalid")
	}
	m = validMessage()
	m.Bcc = []string{"bad\r\naddress@example.net"}
	if m.Validate() == nil {
		t.Fatal("injection in Bcc must be invalid")
	}
}

// The stored source and fingerprint of a message without Cc or Bcc must not
// change: these bytes are what earlier versions wrote, apart from the version.
func TestMessageWithoutCcOrBccEncodesIdentically(t *testing.T) {
	data, err := json.Marshal(validMessage())
	if err != nil {
		t.Fatal(err)
	}
	const golden = `{"From":"a@example.com","To":["b@example.net"],"Subject":"hello","Text":"body","HTML":"","EnhancedProtection":false}`
	if string(data) != golden {
		t.Fatal("message JSON changed:", string(data))
	}
	source, err := EncodeSource(validMessage())
	if err != nil || string(source) != `{"version":2,"message":`+golden+`}` {
		t.Fatal("source JSON changed:", string(source), err)
	}
}

func TestDecodeSource(t *testing.T) {
	good := `{"version":2,"message":{"From":"a@example.com","To":["b@example.net"],"Cc":["c@example.net"],"Subject":"s","Text":"t","EnhancedProtection":false}}`
	source, err := DecodeSource([]byte(good), false)
	if err != nil || source.Version != 2 || !source.ListsRecipients() || len(source.Message.Cc) != 1 {
		t.Fatal("version 2 source", err)
	}
	v1 := `{"version":1,"message":{"From":"a@example.com","To":["b@example.net"],"Subject":"s","Text":"t","EnhancedProtection":true}}`
	if source, err = DecodeSource([]byte(v1), true); err != nil || source.Version != 1 || source.ListsRecipients() {
		t.Fatal("version 1 source", err)
	}
	for name, tc := range map[string]struct {
		data      string
		protected bool
	}{
		"v1 with cc":             {`{"version":1,"message":{"From":"a@example.com","To":["b@example.net"],"Cc":["c@example.net"],"Subject":"s","Text":"t"}}`, false},
		"v1 with bcc":            {`{"version":1,"message":{"From":"a@example.com","To":["b@example.net"],"Bcc":["c@example.net"],"Subject":"s","Text":"t"}}`, false},
		"v3":                     {`{"version":3,"message":{"From":"a@example.com","To":["b@example.net"],"Subject":"s","Text":"t"}}`, false},
		"v0":                     {`{"message":{"From":"a@example.com","To":["b@example.net"],"Subject":"s","Text":"t"}}`, false},
		"unknown field":          {`{"version":2,"message":{"From":"a@example.com","To":["b@example.net"],"Subject":"s","Text":"t","Extra":1}}`, false},
		"trailing data":          {good + `{}`, false},
		"protection mismatch":    {good, true},
		"invalid message":        {`{"version":2,"message":{"From":"a@example.com","To":[],"Subject":"s","Text":"t"}}`, false},
		"not json":               {`nope`, false},
		"unknown envelope field": {`{"version":2,"extra":1,"message":{}}`, false},
	} {
		if _, err := DecodeSource([]byte(tc.data), tc.protected); !errors.Is(err, ErrInvalidSource) {
			t.Fatalf("%s: accepted (%v)", name, err)
		}
	}
}

func TestSourceHeaders(t *testing.T) {
	const prefix = `{"version":2,"message":{"From":"a@example.com","To":["b@example.net"],"Subject":"s","Text":"t","EnhancedProtection":false`
	good := prefix + `,"Headers":[{"Name":"Importance","Value":"High"},{"Name":"X-Priority","Value":"1"}]}}`
	source, err := DecodeSource([]byte(good), false)
	if err != nil || len(source.Message.Headers) != 2 || source.Message.Headers[1].Value != "1" {
		t.Fatal("canonical headers", err)
	}
	// A name the admission policy reserves but that renders safely still
	// decodes: reads never apply policy.
	if _, err := DecodeSource([]byte(prefix+`,"Headers":[{"Name":"X-PM-Tag","Value":"t"}]}}`), false); err != nil {
		t.Fatal("policy-reserved name refused at read time", err)
	}
	m := validMessage()
	m.Headers = []Header{{"X-PM-Tag", "t"}}
	if m.Validate() != nil || CheckHeaderPolicy(m) == nil {
		t.Fatal("read accepts but admission must refuse X-PM-Tag")
	}
	for _, bad := range []string{
		`,"Headers":[{"Name":"Subject","Value":"x"}]}}`,
		`,"Headers":[{"Name":"X-b","Value":"1"},{"Name":"X-a","Value":"1"}]}}`,
		`,"Headers":[{"Name":"X-a","Value":" 1"}]}}`,
		`,"Headers":[{"Name":"X-a","Value":"1","Extra":"x"}]}}`,
		`,"Headers":[{"Name":"X a","Value":"1"}]}}`,
	} {
		if _, err := DecodeSource([]byte(prefix+bad), false); !errors.Is(err, ErrInvalidSource) {
			t.Fatalf("%s accepted (%v)", bad, err)
		}
	}
	m = validMessage()
	m.Headers = []Header{{"Importance", "High"}, {"X-Priority", "1"}}
	data, err := EncodeSource(m)
	if err != nil || !strings.Contains(string(data), `"Headers":[{"Name":"Importance","Value":"High"},{"Name":"X-Priority","Value":"1"}]`) {
		t.Fatal("encoded form", string(data), err)
	}
	round, err := DecodeSource(data, false)
	if err != nil || !reflect.DeepEqual(round.Message.Headers, m.Headers) {
		t.Fatal("round trip", err)
	}
	empty, err := EncodeSource(validMessage())
	if err != nil || strings.Contains(string(empty), "Headers") {
		t.Fatal("Headers present when empty", string(empty), err)
	}
}
