package submission

import (
	"errors"
	"sort"
	"strings"
)

// Custom headers are app-supplied header fields with no Thinpost meaning. The
// stored form is canonical (see CanonicalHeaders) so the idempotency
// fingerprint covers meaning, not ordering. Names and values are never logged
// or echoed: every error below is a constant, and Header redacts itself when
// formatted.

const (
	// MaxCustomHeaders is the most custom headers on one message, and the most
	// header pairs (typed ones included) an HTTP adapter will process.
	MaxCustomHeaders = 50
	// MaxCustomHeaderBytes bounds the custom header block: the sum of
	// name + ": " + value + CRLF over all custom headers.
	MaxCustomHeaderBytes = 16 << 10
	// MaxCustomHeaderNameBytes bounds the sum of len(name)+1 over all custom
	// headers. The DKIM signer writes the h= tag on one line naming every
	// header, so this keeps that line (about 160 bytes of typed names, 39 more
	// with one-click) well inside the 998-byte line limit.
	MaxCustomHeaderNameBytes = 768
	// maxHeaderName is the longest custom header name.
	maxHeaderName = 64
)

// Header is one custom header field.
type Header struct {
	Name  string `json:"Name"`
	Value string `json:"Value"`
}

// String and GoString keep names and values out of logs and test output.
func (Header) String() string   { return "<header redacted>" }
func (Header) GoString() string { return "<header redacted>" }

// HeaderError is a header rejection. It is an ErrInvalidMessage for every
// errors.Is caller. Message is a constant: it may name an entry of the
// server-side reserved table, and never request input.
type HeaderError struct{ Message string }

func (e *HeaderError) Error() string { return e.Message }

// Is makes every header error an ErrInvalidMessage.
func (e *HeaderError) Is(target error) bool { return target == ErrInvalidMessage }

// ErrInvalidHeader is the general header rejection.
var ErrInvalidHeader = &HeaderError{"invalid custom header"}

var (
	errDuplicateHeader = &HeaderError{"duplicate custom header"}
	errEmptyHeader     = &HeaderError{"empty custom header value"}
	ErrTooManyHeaders  = &HeaderError{"too many custom headers"}
	errHeadersTooLarge = &HeaderError{"custom headers too large"}
)

// HeaderErrorMessage returns the constant message of a header rejection.
func HeaderErrorMessage(err error) (string, bool) {
	var h *HeaderError
	if errors.As(err, &h) {
		return h.Message, true
	}
	return "", false
}

type reservedPrefix struct{ lower, entry string }

// reservedNames is the admission policy's list of exact names (lowercase key,
// canonical entry). The first group is the names Build writes or that are typed
// fields: the read-time ceiling (see writtenHeader) never goes beyond it.
var reservedNames = map[string]string{
	"from": "From", "to": "To", "cc": "Cc", "bcc": "Bcc", "subject": "Subject",
	"date": "Date", "message-id": "Message-ID", "mime-version": "MIME-Version",
	"dkim-signature": "DKIM-Signature", "received": "Received", "return-path": "Return-Path",
	"reply-to": "Reply-To", "in-reply-to": "In-Reply-To", "references": "References",
	"list-unsubscribe": "List-Unsubscribe", "list-unsubscribe-post": "List-Unsubscribe-Post",

	"sender": "Sender", "received-spf": "Received-SPF", "authentication-results": "Authentication-Results",
	"domainkey-signature": "DomainKey-Signature", "delivered-to": "Delivered-To",
	"errors-to": "Errors-To", "return-receipt-to": "Return-Receipt-To", "tls-required": "TLS-Required",
	"x-smtpapi": "X-SMTPAPI", "cfbl-address": "CFBL-Address", "cfbl-feedback-id": "CFBL-Feedback-ID",
	"bimi-location": "BIMI-Location", "bimi-indicator": "BIMI-Indicator", "domainkey-status": "DomainKey-Status",
}

// reservedPrefixes include the trailing hyphen.
var reservedPrefixes = []reservedPrefix{
	{"content-", "Content-*"}, {"arc-", "ARC-*"}, {"resent-", "Resent-*"},
	{"x-thinpost-", "X-Thinpost-*"}, {"x-pm-", "X-PM-*"}, {"x-sg-", "X-SG-*"}, {"x-mailgun-", "X-Mailgun-*"},
	{"x-ms-exchange-organization-", "X-MS-Exchange-Organization-*"}, {"x-ms-exchange-forest-", "X-MS-Exchange-Forest-*"},
}

// writtenNames are the exact names Build writes or that are typed fields.
// Content-* (except Content-Language) is also written, see writtenHeader.
var writtenNames = [...]string{
	"from", "to", "cc", "bcc", "subject", "date", "message-id", "mime-version",
	"dkim-signature", "received", "return-path", "reply-to", "in-reply-to", "references",
	"list-unsubscribe", "list-unsubscribe-post",
}

func asciiLowerName(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] >= 0x80 {
			return ""
		}
	}
	return strings.ToLower(name)
}

// writtenHeader reports whether name (lowercase) is one Build writes or one
// typed field renders. It is the only name check read-time validation makes, so
// it may be relaxed but never extended: extending it would make stored sources
// unreadable. Policy additions go in ReservedHeader.
func writtenHeader(lower string) bool {
	for _, n := range writtenNames {
		if lower == n {
			return true
		}
	}
	return strings.HasPrefix(lower, "content-") && lower != "content-language"
}

// ReservedHeader reports whether name (any ASCII case) may not be sent as a
// custom header, and the canonical reserved-table entry that names it.
func ReservedHeader(name string) (string, bool) {
	lower := asciiLowerName(name)
	if lower == "" {
		return "", false
	}
	if entry, ok := reservedNames[lower]; ok {
		return entry, true
	}
	if lower == "content-language" {
		return "", false
	}
	for _, p := range reservedPrefixes {
		if strings.HasPrefix(lower, p.lower) {
			return p.entry, true
		}
	}
	return "", false
}

func isTchar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func validHeaderName(name string) bool {
	if name == "" || len(name) > maxHeaderName {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isTchar(name[i]) {
			return false
		}
	}
	return true
}

// validHeaderValue accepts printable ASCII and HTAB, with no leading or
// trailing SP or HTAB. An empty value passes: admission refuses it separately.
func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if c := value[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return len(value) == 0 || value[0] != ' ' && value[0] != '\t' && value[len(value)-1] != ' ' && value[len(value)-1] != '\t'
}

// NormalizeHeader checks one app-supplied header and returns its stored form:
// the name as sent and the value trimmed of SP and HTAB. It applies the
// admission policy (reserved names, empty values). Errors are constants.
func NormalizeHeader(name, value string) (Header, error) {
	if len(name) > maxHeaderName || len(value) > maxHeaderLine {
		return Header{}, ErrInvalidHeader
	}
	if !validHeaderName(name) {
		return Header{}, ErrInvalidHeader
	}
	if entry, ok := ReservedHeader(name); ok {
		return Header{}, &HeaderError{"reserved header: " + entry}
	}
	value = strings.Trim(value, " \t")
	if !validHeaderValue(value) || len(name)+2+len(value) > maxHeaderLine {
		return Header{}, ErrInvalidHeader
	}
	if value == "" {
		return Header{}, errEmptyHeader
	}
	return Header{Name: name, Value: value}, nil
}

// CanonicalHeaders sorts headers in place by ASCII-lowercase name and returns
// them; nil when there are none. Callers pass a slice they own.
func CanonicalHeaders(headers []Header) []Header {
	if len(headers) == 0 {
		return nil
	}
	sort.SliceStable(headers, func(i, j int) bool {
		return asciiLowerName(headers[i].Name) < asciiLowerName(headers[j].Name)
	})
	return headers
}

// ValidateHeaders is the read-time check: render safety and permanent
// ceilings only. It runs on every stored-source read, so it may be relaxed but
// never tightened. Policy (reserved list, duplicates, empty values) is
// CheckHeaderPolicy, which runs only when a message is admitted.
func ValidateHeaders(headers []Header) error {
	if len(headers) > MaxCustomHeaders {
		return ErrTooManyHeaders
	}
	total, names := 0, 0
	prev := ""
	for _, h := range headers {
		if !validHeaderName(h.Name) || !validHeaderValue(h.Value) || len(h.Name)+2+len(h.Value) > maxHeaderLine {
			return ErrInvalidHeader
		}
		lower := asciiLowerName(h.Name)
		if writtenHeader(lower) || lower < prev {
			return ErrInvalidHeader
		}
		prev = lower
		total += len(h.Name) + 2 + len(h.Value) + 2
		names += len(h.Name) + 1
	}
	if total > MaxCustomHeaderBytes || names > MaxCustomHeaderNameBytes {
		return errHeadersTooLarge
	}
	return nil
}

// CheckHeaderPolicy is the admission-only policy: the full reserved list,
// strictly increasing (no duplicates) names and no empty values. Accept and
// AcceptBatch call it; adapters call it early to answer per item. Reads never
// do, so the policy can change without a reader rollout.
func CheckHeaderPolicy(m Message) error {
	prev := ""
	for _, h := range m.Headers {
		if entry, ok := ReservedHeader(h.Name); ok {
			return &HeaderError{"reserved header: " + entry}
		}
		if h.Value == "" {
			return errEmptyHeader
		}
		lower := asciiLowerName(h.Name)
		if lower == prev {
			return errDuplicateHeader
		}
		if lower < prev {
			return ErrInvalidHeader
		}
		prev = lower
	}
	return nil
}
