package message

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-msgauth/dkim"
	"github.com/zyno-io/thinpost/internal/submission"
)

func headerTestKey(t *testing.T) (*rsa.PrivateKey, func([]byte) bool) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return key, func(data []byte) bool {
		results, err := dkim.VerifyWithOptions(bytes.NewReader(data), &dkim.VerifyOptions{LookupTXT: func(string) ([]string, error) {
			return []string{"v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(pub)}, nil
		}})
		return err == nil && len(results) == 1 && results[0].Err == nil
	}
}

func signedNames(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	parsed, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	signed := map[string]bool{}
	for _, tag := range strings.Split(strings.Join(strings.Fields(parsed.Header.Get("Dkim-Signature")), ""), ";") {
		if list, ok := strings.CutPrefix(tag, "h="); ok {
			for _, name := range strings.Split(list, ":") {
				signed[strings.ToLower(name)] = true
			}
		}
	}
	return signed
}

func TestBuildEmitsAndSignsCustomHeaders(t *testing.T) {
	key, verify := headerTestKey(t)
	headers := []submission.Header{{Name: "Importance", Value: "High"}, {Name: "x-Mixed-Case", Value: "a  b\tc"}, {Name: "X-MSMail-Priority", Value: "High"}, {Name: "X-Priority", Value: "1"}}
	input := submission.Message{From: "a@example.com", To: []string{"b@example.net"}, Subject: "s", Text: "body", InReplyTo: "<p@example.org>", References: "<r@example.org>", Headers: headers}
	opts := Options{Recipient: "b@example.net", ID: "id-1", Date: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), SigningDomain: "example.com", Selector: "mail", Signer: key}
	body, err := Build(input, opts)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	signed := signedNames(t, body)
	for _, h := range headers {
		line := h.Name + ": " + h.Value + "\r\n"
		if bytes.Count(body, []byte("\r\n"+line)) != 1 {
			t.Fatalf("%q not emitted exactly once verbatim", line)
		}
		if !signed[strings.ToLower(h.Name)] {
			t.Fatal("DKIM does not cover", h.Name)
		}
		tampered := bytes.Replace(body, []byte(line), []byte(h.Name+": X"+h.Value+"\r\n"), 1)
		if verify(tampered) {
			t.Fatalf("tampered %q passed DKIM", h.Name)
		}
	}
	if !verify(body) {
		t.Fatal("signature failed verification")
	}
	// Placement: after References, before the body Content-Type.
	refs := bytes.Index(body, []byte("\r\nReferences:"))
	first := bytes.Index(body, []byte("\r\nImportance:"))
	ct := bytes.Index(body[first:], []byte("\r\nContent-Type:"))
	if refs < 0 || first < refs || ct < 0 || len(parsed.Header["Importance"]) != 1 {
		t.Fatal("headers not between References and Content-Type")
	}
	plain, err := Build(submission.Message{From: "a@example.com", To: []string{"b@example.net"}, Subject: "s", Text: "body"}, opts)
	if err != nil || bytes.Contains(bytes.ToLower(plain), []byte("importance")) {
		t.Fatal("custom header emitted for a message without any", err)
	}
	for i, mutate := range []func(*submission.Message){
		func(m *submission.Message) {
			m.Headers = []submission.Header{{Name: "X-A", Value: "a\r\nBcc: x@example.net"}}
		},
		func(m *submission.Message) { m.Headers = []submission.Header{{Name: "Subject", Value: "x"}} },
		func(m *submission.Message) { m.Headers = []submission.Header{{Name: "X-A:B", Value: "x"}} },
		func(m *submission.Message) {
			m.Headers = []submission.Header{{Name: "X-b", Value: "1"}, {Name: "X-a", Value: "1"}}
		},
		func(m *submission.Message) { m.Headers = []submission.Header{{Name: "X-A", Value: " lead"}} },
	} {
		bad := input
		mutate(&bad)
		if _, err = Build(bad, opts); err == nil {
			t.Fatal("invalid Headers accepted by Build", i)
		}
	}
}

// TestBuildDKIMMaximumNameBudget builds with the largest name budget every typed
// header and one-click on: h= is written unfolded, so every line of the
// signature must stay within 998 bytes and the signature must verify.
func TestBuildDKIMMaximumNameBudget(t *testing.T) {
	key, verify := headerTestKey(t)
	var headers []submission.Header
	for i := 0; len(headers) < 48; i++ {
		headers = append(headers, submission.Header{Name: fmt.Sprintf("X-Name-Pad-00%02d", i), Value: "v"})
	}
	if err := submission.ValidateHeaders(headers); err != nil {
		t.Fatal("budget fixture is not at the maximum", err)
	}
	headers = submission.CanonicalHeaders(headers)
	input := submission.Message{
		From: "a@example.com", To: []string{"b@example.net"}, Cc: []string{"c@example.net"}, ReplyTo: []string{"r@example.com"},
		// Text only, so the top level also carries Content-Transfer-Encoding.
		Subject: "s", Text: "body", InReplyTo: "<p@example.org>", References: "<r@example.org>",
		ListUnsubscribe: "<https://example.com/u>", ListUnsubscribePost: true, Headers: headers,
	}
	names := 0
	for _, h := range headers {
		names += len(h.Name) + 1
	}
	if names != submission.MaxCustomHeaderNameBytes {
		t.Fatal("fixture name bytes are not the maximum:", names)
	}
	opts := Options{Recipient: "b@example.net", ListRecipients: true, ID: strings.Repeat("a", 32), Date: time.Unix(0, 0).UTC(), SigningDomain: "example.com", Selector: strings.Repeat("a", 63), Signer: key}
	body, err := Build(input, opts)
	if err != nil {
		t.Fatal(err)
	}
	end := bytes.Index(body, []byte("\r\nFrom:"))
	longest := 0
	for _, line := range bytes.Split(body[:end], []byte("\r\n")) {
		longest = max(longest, len(line))
		if len(line) > 998 {
			t.Fatal("DKIM-Signature line over 998 bytes:", len(line))
		}
	}
	if longest < 930 {
		t.Fatal("h= line is not the long one the test exists for:", longest)
	}
	if !verify(body) {
		t.Fatal("maximum-budget signature failed verification")
	}
}

func TestCheckSignatureLines(t *testing.T) {
	if checkSignatureLines([]byte("a\r\n"+strings.Repeat("b", 998)+"\r\n c\r\n")) != nil {
		t.Fatal("998-byte line refused")
	}
	if checkSignatureLines([]byte("a\r\n"+strings.Repeat("b", 999)+"\r\n")) == nil {
		t.Fatal("999-byte line accepted")
	}
}

// TestBuildWritesOnlyTypedOrReservedHeaders pins that every header Build writes
// itself is a typed field or a reserved name, so a custom header can never
// duplicate one.
func TestBuildWritesOnlyTypedOrReservedHeaders(t *testing.T) {
	key, _ := headerTestKey(t)
	custom := []submission.Header{{Name: "X-Custom", Value: "v"}}
	input := submission.Message{
		From: "a@example.com", To: []string{"b@example.net"}, Cc: []string{"c@example.net"}, Bcc: []string{"d@example.net"}, ReplyTo: []string{"r@example.com"},
		Subject: "s", Text: "body", HTML: "<p>body</p>", InReplyTo: "<p@example.org>", References: "<r@example.org>",
		ListUnsubscribe: "<https://example.com/u>", ListUnsubscribePost: true, Headers: custom,
		Attachments: []submission.Attachment{{Filename: "a.txt", ContentType: "text/plain", Content: []byte("hi")}},
	}
	opts := Options{Recipient: "b@example.net", ListRecipients: true, ID: "id-1", Date: time.Unix(0, 0).UTC(), SigningDomain: "example.com", Selector: "mail", Signer: key, Received: []byte("Received: from x by y; Thu, 01 Jan 1970 00:00:00 +0000\r\n")}
	body, err := Build(input, opts)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name := range parsed.Header {
		if name == "X-Custom" {
			continue
		}
		if _, ok := submission.ReservedHeader(name); !ok {
			t.Fatal("Build writes a header that is not reserved:", name)
		}
	}
}

// TestBuildOversignsFrom: h= names From once more than there are From fields,
// so a From added after signing breaks the signature.
func TestBuildOversignsFrom(t *testing.T) {
	key, verify := headerTestKey(t)
	input := submission.Message{From: "a@example.com", To: []string{"b@example.net"}, Subject: "s", Text: "body", Headers: []submission.Header{{Name: "X-Priority", Value: "1"}}}
	opts := Options{Recipient: "b@example.net", ID: "id-1", Date: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), SigningDomain: "example.com", Selector: "mail", Signer: key}
	body, err := Build(input, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !verify(body) {
		t.Fatal("signature failed verification")
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var h string
	for _, tag := range strings.Split(strings.Join(strings.Fields(parsed.Header.Get("Dkim-Signature")), ""), ";") {
		if list, ok := strings.CutPrefix(tag, "h="); ok {
			h = strings.ToLower(list)
		}
	}
	if strings.Count(":"+h+":", ":from:") != 2 || !strings.HasSuffix(h, ":from") {
		t.Fatal("From not oversigned:", h)
	}
	// A second From anywhere in the header block, top or bottom, must fail.
	for _, injected := range [][]byte{
		append([]byte("From: evil@example.org\r\n"), body...),
		bytes.Replace(body, []byte("\r\n\r\n"), []byte("\r\nFrom: evil@example.org\r\n\r\n"), 1),
	} {
		if verify(injected) {
			t.Fatal("added From passed DKIM")
		}
	}
}
