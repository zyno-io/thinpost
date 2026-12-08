package smtpreply

import (
	"strings"
	"testing"
)

func TestReduce(t *testing.T) {
	long := strings.Repeat("word ", 80)
	cases := []struct{ name, in, want string }{
		{"postfix", "5.1.1 <user@example.com>: Recipient address rejected: User unknown", "5.1.1 <user@example.com>: Recipient address rejected: User unknown"},
		{"multi-line repeated code", "5.1.1 The email account does not exist.\n5.1.1 Check the address.\n5.1.1", "5.1.1 The email account does not exist. Check the address."},
		{"other code on later line kept", "5.1.1 first\n5.2.1 second", "5.1.1 first 5.2.1 second"},
		{"no code on first line", "no such user\n5.1.1 again", "no such user 5.1.1 again"},
		{"code prefix of longer token kept", "5.1.1 first\n5.1.10 second", "5.1.1 first 5.1.10 second"},
		{"non-ASCII", "café ☃ gone", "caf? ? gone"},
		{"invalid UTF-8", "bad \xff\xfe byte", "bad ?? byte"},
		{"controls", "a\x1b[31mb\x00c\x7fd", "a[31mbcd"},
		{"tabs and CRLF", "one\ttwo\r\nthree\vfour\ffive", "one two three four five"},
		{"whitespace only", " \t\r\n \n ", ""},
		{"empty", "", ""},
		{"token masked", "<b+0123456789abcdef0123456789ABCDEF@bounce.example.net>: Sender address rejected", "<b+<token>@bounce.example.net>: Sender address rejected"},
		{"short token kept", "b+0123456789abcdef", "b+0123456789abcdef"},
		{"exactly max", strings.Repeat("a", MaxBytes), strings.Repeat("a", MaxBytes)},
		{"cut at word", long, strings.TrimSpace(strings.Repeat("word ", 50)) + "..."},
		{"cut without word", strings.Repeat("a", 400), strings.Repeat("a", MaxBytes-3) + "..."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Reduce(tc.in)
			if tc.name == "cut at word" {
				if len(got) > MaxBytes || !strings.HasSuffix(got, "...") || !Valid(got) {
					t.Fatalf("Reduce = %q", got)
				}
			} else if got != tc.want {
				t.Fatalf("Reduce(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got != "" && !Valid(got) {
				t.Fatalf("Reduce output %q is not Valid", got)
			}
			if again := Reduce(got); again != got {
				t.Fatalf("not idempotent: %q then %q", got, again)
			}
		})
	}
}

func TestReduceCutsRawInput(t *testing.T) {
	got := Reduce(strings.Repeat("x ", 100000))
	if len(got) > MaxBytes {
		t.Fatalf("length %d", len(got))
	}
	if !Valid(got) {
		t.Fatalf("not valid: %q", got)
	}
}

func TestTokenMaskedBeforeCap(t *testing.T) {
	// The token straddles the 256 byte mark; masking first shrinks it.
	in := strings.Repeat("a", 240) + " b+0123456789abcdef0123456789abcdef"
	got := Reduce(in)
	if strings.Contains(got, "0123456789abcdef") || !strings.HasSuffix(got, "b+<token>") {
		t.Fatalf("Reduce = %q", got)
	}
}

// A token that straddles the raw cut, or is cut in the middle, leaks no hex run.
func TestTokenMaskedAtTheRawCut(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	for _, pad := range []int{4000, 4070, 4090, 4093, 4094, 4095, 4096} {
		got := Reduce(strings.Repeat("\x00", pad) + "<b+" + token + "@bounce.example.com>")
		for n := 8; n <= 32; n += 8 {
			if strings.Contains(got, token[:n]) {
				t.Fatalf("pad %d leaked %q in %q", pad, token[:n], got)
			}
		}
	}
	// Spaces instead of NULs, so the token's position is visible in the output.
	got := Reduce(strings.Repeat("x", 4070) + "<b+" + token)
	if strings.Contains(got, "0123") {
		t.Fatalf("leaked %q", got)
	}
}

func TestValid(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"550 ok", true},
		{"a", true},
		{strings.Repeat("a", MaxBytes), true},
		{strings.Repeat("a", MaxBytes+1), false},
		{"", false},
		{" a", false},
		{"a ", false},
		{"a  b", false},
		{"a\tb", false},
		{"a\nb", false},
		{"café", false},
		{"a\x7fb", false},
		{"<user@example.com>", true},
	}
	for _, tc := range cases {
		if got := Valid(tc.in); got != tc.want {
			t.Errorf("Valid(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func FuzzReduce(f *testing.F) {
	for _, seed := range []string{"", "5.1.1 user unknown", "5.1.1 a\n5.1.1 b", "\xff\x00\t\r\n", "b+0123456789abcdef0123456789abcdef", strings.Repeat("ab ", 200), "é☃"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := Reduce(raw)
		if got != "" && !Valid(got) {
			t.Fatalf("invalid output %q", got)
		}
		if again := Reduce(got); again != got {
			t.Fatalf("not idempotent: %q then %q", got, again)
		}
	})
}
