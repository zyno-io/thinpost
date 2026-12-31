package postgres

import (
	"strings"
	"testing"
)

func TestHardBounceSuppressionRule(t *testing.T) {
	const textOK = "User unknown"
	const exchangeUnknown = "Recipient address rejected: Access denied. For more information see https://example.com/errors [mail.example.com 2026-01-01T00:00:00.000Z 0123456789ABCDEF]"
	for _, tc := range []struct {
		name             string
		outcome          string
		code             int
		stage, enhanced  string
		text             string
		suppress, expire bool
	}{
		// Permanent tier.
		{"5.1.1", "rejected", 550, "RCPT", "5.1.1", "", true, false},
		{"5.1.1 with a policy word in the text", "rejected", 550, "RCPT", "5.1.1", "blocked by policy", true, false},
		{"5.1.3", "rejected", 553, "RCPT", "5.1.3", "", true, false},
		{"5.1.10", "rejected", 550, "RCPT", "5.1.10", "", true, false},
		{"5.1.1 on a 5xx other than 550", "rejected", 511, "RCPT", "5.1.1", "", true, false},
		// Expiring tier.
		{"5.2.1", "rejected", 550, "RCPT", "5.2.1", "", true, true},
		{"5.1.6", "rejected", 551, "RCPT", "5.1.6", "", true, true},
		{"bare 550 with text", "rejected", 550, "RCPT", "", textOK, true, true},
		{"bare 550 with a word that only contains a guard word", "rejected", 550, "RCPT", "", "Unlimited mailboxes are unlisted", true, true},
		// Exchange Online's unknown recipient: 5.4.1 counts only with its text.
		{"5.4.1 from Exchange Online", "rejected", 550, "RCPT", "5.4.1", exchangeUnknown, true, true},
		{"5.4.1 text in another case", "rejected", 550, "RCPT", "5.4.1", strings.ToUpper(exchangeUnknown), true, true},
		{"misplaced 5.4.1 with the text", "rejected", 550, "RCPT", "", "Recipient address rejected: Access denied (5.4.1)", true, true},
		{"5.4.1 with other text", "rejected", 550, "RCPT", "5.4.1", "No answer from host", false, false},
		{"5.4.1 with only access denied", "rejected", 550, "RCPT", "5.4.1", "Access denied", false, false},
		{"5.4.1 without text", "rejected", 550, "RCPT", "5.4.1", "", false, false},
		{"5.4.1 at MAIL", "rejected", 550, "MAIL", "5.4.1", exchangeUnknown, false, false},
		{"5.4.1 at DATA", "rejected", 550, "DATA", "5.4.1", exchangeUnknown, false, false},
		{"5.4.1 with a 4xx code", "rejected", 450, "RCPT", "5.4.1", exchangeUnknown, false, false},
		{"5.7.1 with the Exchange text", "rejected", 550, "RCPT", "5.7.1", exchangeUnknown, false, false},
		{"bare 550 with the Exchange text", "rejected", 550, "RCPT", "", "Recipient address rejected: Access denied", false, false},
		// The bare-550 guard and its absence of text.
		{"bare 550 without text", "rejected", 550, "RCPT", "", "", false, false},
		{"bare 550 with invalid text", "rejected", 550, "RCPT", "", " no ", false, false},
		{"bare 550 other codes", "rejected", 551, "RCPT", "", textOK, false, false},
		{"bare 554", "rejected", 554, "RCPT", "", textOK, false, false},
		{"bare 450", "rejected", 450, "RCPT", "", textOK, false, false},
		// An enhanced code placed elsewhere in the text decides instead.
		{"misplaced 5.1.0", "rejected", 550, "RCPT", "", "#5.1.0 Address rejected.", false, false},
		{"misplaced 5.7.1 first", "rejected", 550, "RCPT", "", "5.7.1: Client host rejected", false, false},
		{"misplaced 5.7.1 in parentheses", "rejected", 550, "RCPT", "", "Message rejected (5.7.1) - IP 192.0.2.1 not permitted", false, false},
		{"misplaced 5.1.1", "rejected", 550, "RCPT", "", "Requested action not taken: mailbox unavailable (#5.1.1)", true, false},
		{"misplaced 5.2.1", "rejected", 550, "RCPT", "", "Mailbox disabled (5.2.1)", true, true},
		{"misplaced 4.2.1", "rejected", 550, "RCPT", "", "Mailbox busy 4.2.1", false, false},
		{"misplaced 5.1.1 beats a guard word", "rejected", 550, "RCPT", "", "Blocked? no: unknown user (5.1.1)", true, false},
		{"an IP is not a code", "rejected", 550, "RCPT", "", "No such user at 10.5.1.1", true, true},
		// Everything else.
		{"5.1.0", "rejected", 550, "RCPT", "5.1.0", textOK, false, false},
		{"5.1.2", "rejected", 550, "RCPT", "5.1.2", textOK, false, false},
		{"5.1.4", "rejected", 550, "RCPT", "5.1.4", textOK, false, false},
		{"5.1.5", "rejected", 550, "RCPT", "5.1.5", textOK, false, false},
		{"5.1.7", "rejected", 550, "RCPT", "5.1.7", textOK, false, false},
		{"5.1.8", "rejected", 550, "RCPT", "5.1.8", textOK, false, false},
		{"5.1.9", "rejected", 550, "RCPT", "5.1.9", textOK, false, false},
		{"5.1.11", "rejected", 550, "RCPT", "5.1.11", textOK, false, false},
		{"5.1.12", "rejected", 550, "RCPT", "5.1.12", textOK, false, false},
		{"5.2.2", "rejected", 552, "RCPT", "5.2.2", textOK, false, false},
		{"5.7.1", "rejected", 550, "RCPT", "5.7.1", textOK, false, false},
		{"4.2.1 as 5xx", "rejected", 550, "RCPT", "4.2.1", textOK, false, false},
		{"5.1.1 at MAIL", "rejected", 550, "MAIL", "5.1.1", textOK, false, false},
		{"5.1.1 at DATA", "rejected", 550, "DATA", "5.1.1", textOK, false, false},
		{"5.1.1 without a stage", "rejected", 550, "", "5.1.1", textOK, false, false},
		{"bare 550 at MAIL", "rejected", 550, "MAIL", "", textOK, false, false},
		{"bare 550 at DATA", "rejected", 550, "DATA", "", textOK, false, false},
		{"5.1.1 with a 4xx code", "rejected", 450, "RCPT", "5.1.1", textOK, false, false},
		{"route_rejected", "route_rejected", 550, "RCPT", "5.1.1", textOK, false, false},
		{"accepted", "accepted", 250, "RCPT", "5.1.1", "", false, false},
		{"uncertain", "uncertain", 0, "RCPT", "5.1.1", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			suppress, expiring := hardBounceSuppression(tc.outcome, tc.code, tc.stage, tc.enhanced, tc.text)
			if suppress != tc.suppress || expiring != tc.expire {
				t.Fatalf("got suppress=%v expiring=%v", suppress, expiring)
			}
		})
	}
}

// Every guard word blocks a bare 550, whatever its case or position.
func TestBareRejectionPolicyWordGuard(t *testing.T) {
	for _, text := range []string{
		"Rejected because 192.0.2.1 is in a black list at dnsbl.example.net",
		"Access denied - Invalid HELO name (See RFC2821)",
		"Unauthenticated email is not accepted from this domain",
		"Unverified return address",
		"Your IP address 192.0.2.1 is not allowed",
		"Rejected - dynamic IP address",
		"Connection refused by policy",
		"No PTR record for 192.0.2.1",
		"Bad rDNS or reverse lookup",
		"Relaying not permitted",
	} {
		if suppress, _ := hardBounceSuppression("rejected", 550, "RCPT", "", text); suppress {
			t.Errorf("%q suppressed", text)
		}
	}
	for _, text := range []string{"No such user here", "User unknown", "mailbox unavailable"} {
		if suppress, expiring := hardBounceSuppression("rejected", 550, "RCPT", "", text); !suppress || !expiring {
			t.Errorf("%q did not suppress", text)
		}
	}
	for _, word := range []string{"sender", "verify", "verification", "relay", "relaying", "prohibited", "prohibition", "policy", "policies", "blocked", "block", "blacklisted", "blocklist", "blocklisted", "listed", "spam", "spammer", "reputation", "rbl", "dnsbl", "dmarc", "spf", "dkim", "auth", "authentication", "rate", "limit", "limited", "limits"} {
		for _, text := range []string{"Rejected: " + word, strings.ToUpper(word) + " check failed", "x " + word + ", y"} {
			if suppress, _ := hardBounceSuppression("rejected", 550, "RCPT", "", text); suppress {
				t.Errorf("%q suppressed", text)
			}
		}
	}
	// With an enhanced status the guard words are never read.
	if suppress, _ := hardBounceSuppression("rejected", 550, "RCPT", "5.1.1", "spam blocked sender"); !suppress {
		t.Error("the text blocked an enhanced-status suppression")
	}
}
