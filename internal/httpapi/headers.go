package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strings"

	"github.com/zyno-io/thinpost/internal/submission"
)

// Header names and values may contain addresses or tokens: errors here never
// include them. List-Unsubscribe, List-Unsubscribe-Post, In-Reply-To,
// References and Reply-To map to typed message fields; every other name is a
// custom header unless it is reserved (see submission.ReservedHeader).
// Cc and Bcc are reserved: they would add recipients (or, for Bcc, reveal them).
type headerPair struct{ name, value string }

// postmarkDropped are names Postmark clients export from a mail library (the
// postmark gem and Rails send them) and that Thinpost always writes itself. The
// Postmark route alone drops them silently, before normalization.
var postmarkDropped = map[string]bool{
	"message-id": true, "mime-version": true, "date": true, "content-type": true, "content-transfer-encoding": true,
}

// postmarkHeaders decodes Postmark's Headers:[{Name,Value}] array.
func postmarkHeaders(raw []byte) ([]headerPair, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, submission.ErrInvalidMessage
	}
	var items []struct {
		Name  *string `json:"Name"`
		Value *string `json:"Value"`
	}
	// The cap counts kept pairs below; this bounds the dropped ones too.
	if err := decodeStrictList(raw, &items); err != nil {
		return nil, submission.ErrInvalidMessage
	}
	if len(items) > 2*submission.MaxCustomHeaders {
		return nil, submission.ErrTooManyHeaders
	}
	pairs := make([]headerPair, 0, len(items))
	for _, item := range items {
		if item.Name == nil || item.Value == nil {
			return nil, submission.ErrInvalidMessage
		}
		if postmarkDropped[asciiLower(*item.Name)] {
			continue
		}
		pairs = append(pairs, headerPair{*item.Name, *item.Value})
	}
	if len(pairs) > submission.MaxCustomHeaders {
		return nil, submission.ErrTooManyHeaders
	}
	return pairs, nil
}

// objectHeaders decodes the Resend, SendGrid and native headers object of strings.
func objectHeaders(raw []byte) ([]headerPair, error) {
	var values map[string]string
	if err := decodeStrictObject(raw, &values); err != nil {
		return nil, submission.ErrInvalidMessage
	}
	if len(values) > submission.MaxCustomHeaders {
		return nil, submission.ErrTooManyHeaders
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	pairs := make([]headerPair, 0, len(names))
	for _, name := range names {
		pairs = append(pairs, headerPair{name, values[name]})
	}
	return pairs, nil
}

// headerMessage returns the constant message of a header rejection, or def.
func headerMessage(err error, def string) string {
	if msg, ok := submission.HeaderErrorMessage(err); ok {
		return msg
	}
	return def
}

// asciiLower lowercases an ASCII header name. A name with any non-ASCII byte
// returns "", which matches no allowed header: Unicode folding would map, for
// example, U+0130 to "i".
func asciiLower(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] >= 0x80 {
			return ""
		}
	}
	return strings.ToLower(name)
}

// applyHeaders routes List-Unsubscribe, List-Unsubscribe-Post, In-Reply-To,
// References and Reply-To (case-insensitive, no duplicates) to their typed
// fields and every other pair to msg.Headers in canonical form. A Reply-To
// header together with the provider's own reply field is rejected: adapters set
// that field first. URI validation happens in submission.Message.Validate;
// threading values are normalized here so the stored and fingerprinted form is
// canonical. msg.Headers is replaced, never mutated in place.
func applyHeaders(msg *submission.Message, pairs []headerPair) error {
	if len(pairs) > submission.MaxCustomHeaders {
		return submission.ErrTooManyHeaders
	}
	var haveList, havePost, haveInReplyTo, haveRefs, haveReplyTo bool
	var custom []submission.Header
	for _, pair := range pairs {
		switch asciiLower(pair.name) {
		case "list-unsubscribe":
			if haveList || pair.value == "" {
				return submission.ErrInvalidMessage
			}
			haveList = true
			msg.ListUnsubscribe = pair.value
		case "list-unsubscribe-post":
			if havePost || pair.value != submission.ListUnsubscribePostValue {
				return submission.ErrInvalidMessage
			}
			havePost = true
			msg.ListUnsubscribePost = true
		case "in-reply-to":
			value, err := submission.NormalizeInReplyTo(pair.value)
			if haveInReplyTo || err != nil {
				return submission.ErrInvalidMessage
			}
			haveInReplyTo = true
			msg.InReplyTo = value
		case "references":
			value, err := submission.NormalizeReferences(pair.value)
			if haveRefs || err != nil {
				return submission.ErrInvalidMessage
			}
			haveRefs = true
			msg.References = value
		case "reply-to":
			// An empty value means no reply address (callers send replyTo || ''); it
			// still counts as the header being present for duplicate detection.
			addresses, err := parseAddressList(pair.value)
			if haveReplyTo || err != nil || len(msg.ReplyTo) > 0 && len(addresses) > 0 {
				return submission.ErrInvalidMessage
			}
			haveReplyTo = true
			if len(addresses) > 0 {
				msg.ReplyTo = addresses
			}
		default:
			header, err := submission.NormalizeHeader(pair.name, pair.value)
			if err != nil {
				return err
			}
			custom = append(custom, header)
		}
	}
	if havePost && !haveList {
		return submission.ErrInvalidMessage
	}
	msg.Headers = submission.CanonicalHeaders(custom)
	if err := submission.CheckHeaderPolicy(*msg); err != nil {
		return err
	}
	// The size ceilings are read-time checks; run them here too so an
	// oversized set gets the header-specific message, not admission's generic one.
	return submission.ValidateHeaders(msg.Headers)
}

func decodeStrictList(data []byte, target any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' || rejectAmbiguousJSONFields(data) != nil {
		return submission.ErrInvalidMessage
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return submission.ErrInvalidMessage
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return submission.ErrInvalidMessage
	}
	return nil
}
