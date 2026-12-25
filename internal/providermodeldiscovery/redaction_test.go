package providermodeldiscovery

import (
	"errors"
	"testing"
)

func TestRedactErrorWithholdsCredentialDamagedByEscapeSequence(t *testing.T) {
	const secret = "opaque-subscription-bearer"
	// A secret whose own digit reads as a CSI parameter is damaged the same way.
	if err := RedactError(errors.New("expired opaque-\x1b[9subscription now"), "opaque-9subscription"); !errors.Is(err, errWithheldDiscoveryDetails) {
		t.Fatalf("digit-led damaged secret was not withheld: %q", err)
	}
	for _, message := range []string{
		"expired opaque-\x1b[subscription-bearer now",
		"expired opaque-\x1b[9subscription-bearer now",
		"expired opaque-\x1b[?25subscription-bearer now",
		"expired opaque-\x1b]subscription-bearer now",
		// An OSC string can end with ST (ESC backslash) inside the credential.
		"expired \x1b]0;o\x1b\\paque-subscription-bearer now",
	} {
		err := RedactError(errors.New(message), secret)
		if !errors.Is(err, errWithheldDiscoveryDetails) {
			t.Fatalf("RedactError(%q) = %q, want withheld", message, err)
		}
	}
}

// A secret that only the display holds must not make up for one that it damages.
func TestRedactErrorWithholdsDamagedCredentialBesideAWholeOne(t *testing.T) {
	const before, after = "opaque-old-subscription", "opaque-new-subscription"
	for _, message := range []string{
		"opaque-\x1b[31mold-subscription and opaque-\x1b[new-subscription",
		"opaque-\x1b[new-subscription and opaque-\x1b[31mold-subscription",
		"opaque-\x1b[31mnew-subscription and opaque-\x1b[new-subscription",
		"opaque-\x1b[31mold-subscription and \x1b[opaque-new-subscription",
		// A string that starts in front of the secret and ends inside it.
		"opaque-\x1b[31mold-subscription and \x1b]0;opaque-new-\asubscription",
		"\x1b]0;o\apaque-new-subscription and opaque-\x1b[31mold-subscription",
		"opaque-\x1b[31mold-subscription and \x1b]0;opaque-new-\x1b\\subscription",
	} {
		if err := RedactError(errors.New(message), before, after); !errors.Is(err, errWithheldDiscoveryDetails) {
			t.Errorf("RedactError(%q) = %q, want withheld", message, err)
		}
	}

	const whole = "\x1b[31mopaque-old-subscription\x1b[0m, opaque-\x1b[1mnew-subscription, caf\u00e9"
	if got := RedactError(errors.New(whole), before, after).Error(); got != "[REDACTED], [REDACTED], caf\u00e9" {
		t.Errorf("whole credentials: got %q", got)
	}
}

func TestRedactErrorKeepsVisibleGapsAndOrdinaryText(t *testing.T) {
	const secret = "opaque-subscription-bearer"
	// A whole sequence between the halves leaves a visible gap in both
	// readings, so neither holds the secret and the text is kept as shown.
	if got := RedactError(errors.New("expired opaque-\x1b7subscription-bearer now"), secret).Error(); got != "expired opaque-7subscription-bearer now" {
		t.Fatalf("whole sequence split: got %q", got)
	}
	const ordinary = "upstream returned 503:\tservice\nunavailable \x1b[31mretry\x1b[0m"
	if got := RedactError(errors.New(ordinary), secret).Error(); got != "upstream returned 503:\tservice\nunavailable retry" {
		t.Fatalf("ordinary error text changed: %q", got)
	}
}

func TestRedactErrorFindsASecretWithAnInvisibleRune(t *testing.T) {
	const secret = "opaque-\u200bsubscription"
	for _, message := range []string{"expired " + secret + " now", "expired opaque-subscription now"} {
		if got := RedactError(errors.New(message), secret).Error(); got != "expired [REDACTED] now" {
			t.Errorf("RedactError(%q) = %q", message, got)
		}
	}
}

func TestRedactErrorDropsDefaultIgnorableSplits(t *testing.T) {
	const secret = "opaque-subscription-bearer"
	for _, split := range []string{"͏", "️", "᠋", "\U000E0100"} {
		got := RedactError(errors.New("expired opaque-"+split+"subscription-bearer now"), secret).Error()
		if got != "expired [REDACTED] now" {
			t.Fatalf("split %U: got %q", []rune(split)[0], got)
		}
	}
}
