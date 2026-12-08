package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zyno-io/thinpost/internal/submission"
)

func TestCustomHeadersConflictWhenChangedReplayWhenSameAndAreStored(t *testing.T) {
	repo := &memoryRepository{}
	objects := &memoryObjects{}
	service := testService(t, repo, objects)
	req := validRequest()
	app := submission.App{ID: "app-a"}
	req.Message.Headers = []submission.Header{{Name: "Importance", Value: "High"}, {Name: "X-Priority", Value: "1"}}
	first, err := service.Accept(context.Background(), app, req)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := service.Accept(context.Background(), app, req); err != nil || !replay.Replayed || replay.ID != first.ID {
		t.Fatal("identical headers did not replay", err)
	}
	req.Message.Headers = []submission.Header{{Name: "Importance", Value: "Low"}, {Name: "X-Priority", Value: "1"}}
	if _, err := service.Accept(context.Background(), app, req); !errors.Is(err, submission.ErrIdempotencyConflict) {
		t.Fatal("changed header value did not conflict", err)
	}
	var source struct{ Message submission.Message }
	if err := json.Unmarshal(objects.objects[repo.records[len(repo.records)-1].ObjectKey], &source); err != nil || len(source.Message.Headers) != 2 || source.Message.Headers[0].Value != "High" {
		t.Fatal("headers not durably stored", err)
	}
}

// Adapters canonicalize before Accept, so a reordered request reaches Accept as
// the same Message and replays; a non-canonical Message is refused.
func TestCustomHeadersNonCanonicalRefused(t *testing.T) {
	service := testService(t, &memoryRepository{}, &memoryObjects{})
	app := submission.App{ID: "app-a"}
	for name, headers := range map[string][]submission.Header{
		"unsorted":    {{Name: "X-b", Value: "1"}, {Name: "X-a", Value: "1"}},
		"untrimmed":   {{Name: "X-a", Value: " 1"}},
		"duplicate":   {{Name: "X-a", Value: "1"}, {Name: "x-A", Value: "2"}},
		"empty value": {{Name: "X-a", Value: ""}},
		"reserved":    {{Name: "X-PM-Tag", Value: "t"}},
		"written":     {{Name: "Message-ID", Value: "<x@example.org>"}},
	} {
		req := validRequest()
		req.Message.Headers = headers
		_, err := service.Accept(context.Background(), app, req)
		if !errors.Is(err, submission.ErrInvalidMessage) {
			t.Fatal(name, "accepted", err)
		}
		if _, ok := submission.HeaderErrorMessage(err); !ok {
			t.Fatal(name, "lost its header message", err)
		}
	}
}

func TestBatchRefusesBadHeadersBeforeAnyUpload(t *testing.T) {
	repo := &memoryBatchRepository{memoryRepository: &memoryRepository{}}
	objects := &memoryObjects{}
	service := testService(t, repo, objects)
	req := batchRequest()
	req.Messages[len(req.Messages)-1].Headers = []submission.Header{{Name: "X-SG-EID", Value: "x"}}
	_, err := service.AcceptBatch(context.Background(), submission.App{ID: "app-a"}, req)
	if _, ok := submission.HeaderErrorMessage(err); !ok || !errors.Is(err, submission.ErrInvalidMessage) || len(objects.objects) != 0 {
		t.Fatal("batch with a reserved header", err)
	}
}

// With the largest name budget, every typed header and one-click on or off, the
// preflight (maximum RSA key, maximum selector) still builds, signs and fits.
func TestPreflightCustomHeadersAtMaximumBudget(t *testing.T) {
	var headers []submission.Header
	for i := 0; i < 48; i++ {
		headers = append(headers, submission.Header{Name: fmt.Sprintf("X-Name-Pad-00%02d", i), Value: "v"})
	}
	m := validRequest().Message
	m.Cc, m.ReplyTo = []string{"c@example.net"}, []string{"r@example.com"}
	m.InReplyTo, m.References = "<p@example.org>", "<r@example.org>"
	m.ListUnsubscribe, m.ListUnsubscribePost = "<https://example.com/u>", true
	m.Headers = submission.CanonicalHeaders(headers)
	for _, oneClick := range []bool{false, true} {
		if err := preflight(m, oneClick); err != nil {
			t.Fatal("maximum header budget refused, one-click", oneClick, err)
		}
	}
}

func TestHeaderBlockFits(t *testing.T) {
	block := func(fields int, extra string) []byte {
		var b strings.Builder
		for i := 0; i < fields; i++ {
			fmt.Fprintf(&b, "X-%d: v\r\n", i)
		}
		return []byte(b.String() + extra + "\r\nbody")
	}
	if !headerBlockFits(block(maxHeaderFields, "")) || headerBlockFits(block(maxHeaderFields+1, "")) {
		t.Fatal("field count boundary")
	}
	// A folded continuation is not another field.
	if !headerBlockFits(block(maxHeaderFields, " continued\r\n")) {
		t.Fatal("continuation counted as a field")
	}
	big := []byte("X-A: " + strings.Repeat("v", 70<<10) + "\r\n\r\nbody")
	if headerBlockFits(big) || headerBlockFits([]byte("no end of headers")) {
		t.Fatal("oversized or unterminated block fits")
	}
}
