package acceptance

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"io"
	"math/big"
	"net/mail"
	"strings"
	"time"

	"github.com/zyno-io/thinpost/internal/edgeprotocol"
	"github.com/zyno-io/thinpost/internal/message"
	"github.com/zyno-io/thinpost/internal/rawmime"
	"github.com/zyno-io/thinpost/internal/submission"
	"github.com/zyno-io/thinpost/internal/tracking"
)

// This public, fixed sizing key never encrypts a delivered link. It measures
// the same self-contained encrypted link format without access to runtime keys.
var preflightTrackingKeys = tracking.NewSizingLinkKeys()

// Preflight signs no real mail. It measures an actual MIME rendering using a
// maximum-size supported RSA signature, selector and recipient header.
// Tracking is rendered with a maximum-length placeholder origin. That is an
// upper bound on any real rendering: a configured origin is validated by
// tracking.NormalizeOrigin to ASCII letters, digits, '-', '.' and a numeric
// port, at most MaxOriginBytes, so it needs no HTML or quoted-printable
// escaping, and a link payload has a fixed size per destination.
// The independent preparation limit remains authoritative for stored messages
// produced by older versions and for future implementation changes.
//
// With one-click on, preparation replaces the message's own List-Unsubscribe
// headers with its own, but the app can switch one-click off before the message
// is prepared, and then the message's own headers go out. So a message with its
// own headers must fit both ways.
func preflight(m submission.Message, listUnsubscribe bool) error {
	if listUnsubscribe && (m.ListUnsubscribe != "" || m.ListUnsubscribePost) {
		if err := preflightMessage(m, false); err != nil {
			return err
		}
	}
	return preflightMessage(m, listUnsubscribe)
}

// sizingUnsubscribeLink is the longest one-click link preparation can write:
// the longest permitted origin, and a v2 payload that is fixed-size for a
// delivery ID. It is the value of the List-Unsubscribe header, in angle brackets.
func sizingUnsubscribeLink() (string, error) {
	origin := "https://" + strings.Repeat("a", tracking.MaxOriginBytes-len("https://"))
	link, err := preflightTrackingKeys.UnsubscribeLink(origin, strings.Repeat("a", 32))
	if err != nil {
		return "", submission.ErrInvalidMessage
	}
	return "<" + link + ">", nil
}

func preflightMessage(m submission.Message, listUnsubscribe bool) error {
	prepared := m
	if listUnsubscribe {
		value, err := sizingUnsubscribeLink()
		if err != nil {
			return err
		}
		prepared.ListUnsubscribe, prepared.ListUnsubscribePost = value, true
	}
	if m.Tracking != nil {
		origin := "https://" + strings.Repeat("a", tracking.MaxOriginBytes-len("https://"))
		html, mappings, err := tracking.Rewrite(m.HTML, tracking.Options{Origin: origin, Links: preflightTrackingKeys, Opens: m.Tracking.Opens, Clicks: m.Tracking.Clicks})
		if err != nil {
			return submission.ErrInvalidMessage
		}
		// Preparation retains the original HTML if no tracking mapping was
		// created, so measure that same representation in this case.
		if len(mappings) > 0 {
			prepared.HTML = html
		}
	}
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return submission.ErrInvalidMessage
	}
	at := strings.LastIndexByte(from.Address, '@')
	if at < 1 {
		return submission.ErrInvalidMessage
	}
	// The To and Cc headers list every recipient on every copy, so the size does
	// not depend on which recipient is rendered.
	for _, raw := range m.Envelope() {
		if _, err := mail.ParseAddress(raw); err != nil {
			return submission.ErrInvalidMessage
		}
	}
	final, err := message.Build(prepared, message.Options{
		Recipient: m.To[0], ListRecipients: true, ID: strings.Repeat("a", 32), Date: time.Unix(0, 0).UTC(),
		SigningDomain: strings.ToLower(from.Address[at+1:]), Selector: strings.Repeat("a", 63), Signer: sizingSigner{},
	})
	if err != nil || len(final)+4096 > edgeprotocol.MaxMIMEBytes || !headerBlockFits(final) {
		return submission.ErrInvalidMessage
	}
	return nil
}

// maxHeaderFields is the field limit of the readers that parse delivered
// headers (messagebody); preparation adds one Received field after Build.
const maxHeaderFields = 256 - 1

// headerBlockFits checks the built message's header block against the readers
// that parse it later: the size bound preparation applies
// (rawmime.MaxPreparedHeaders) and the field count.
func headerBlockFits(final []byte) bool {
	end := bytes.Index(final, []byte("\r\n\r\n"))
	if end < 0 || end+2 > rawmime.MaxPreparedHeaders {
		return false
	}
	fields := 0
	for _, line := range bytes.Split(final[:end], []byte("\r\n")) {
		if len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
			fields++
		}
	}
	return fields <= maxHeaderFields
}

type sizingSigner struct{}

func (sizingSigner) Public() crypto.PublicKey {
	return &rsa.PublicKey{N: new(big.Int).Lsh(big.NewInt(1), message.MaxDKIMRSABits-1), E: 65537}
}

func (sizingSigner) Sign(_ io.Reader, _ []byte, _ crypto.SignerOpts) ([]byte, error) {
	// A fixed-width stand-in, never a usable signature.
	return make([]byte, message.MaxDKIMRSABits/8), nil
}

var _ crypto.Signer = sizingSigner{}
