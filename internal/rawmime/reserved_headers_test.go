package rawmime

import (
	"testing"

	"github.com/zyno-io/thinpost/internal/submission"
)

// The HTTP routes refuse app headers by submission.ReservedHeader; the SMTP
// route strips them by alwaysDropped. The two lists are separate on purpose
// (different semantics), so this pins that nothing the SMTP route drops or
// reads as a control can be sent as a custom header over HTTP.
func TestSMTPDroppedAndControlHeadersAreReservedOverHTTP(t *testing.T) {
	names := append([]string{}, alwaysDropped[:]...)
	names = append(names, "X-Thinpost-Hold", "X-Thinpost-Track-Opens", "X-Thinpost-Track-Clicks", "DKIM-Signature", "Bcc", "Reply-To", "List-Unsubscribe", "List-Unsubscribe-Post")
	for _, name := range names {
		if _, ok := submission.ReservedHeader(name); !ok {
			t.Fatalf("%s is dropped or read by the SMTP route but not reserved over HTTP", name)
		}
	}
}
