//go:build !js

package wallet

import (
	"testing"
	"time"

	"castlekeep-console/watchtower"
)

func TestTwoStepCodes(t *testing.T) {
	// RFC 6238's SHA-1 examples (its key, the last 6 of its 8 digits).
	key := []byte("12345678901234567890")
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := watchtower.TotpCode(key, ts/watchtower.TwoStepPeriod); got != want {
			t.Fatalf("code at %d: %s, want %s", ts, got, want)
		}
	}
	now := time.Unix(1234567890, 0)
	cur := now.Unix() / watchtower.TwoStepPeriod
	for d, ok := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		if _, got, _ := watchtower.TotpCheck(key, watchtower.TotpCode(key, cur+d), now, 0); got != ok {
			t.Fatalf("a code %d steps away: %v", d, got)
		}
	}
	c := watchtower.TotpCode(key, cur)
	if s, ok, _ := watchtower.TotpCheck(key, c[:3]+" "+c[3:], now, 0); !ok || s != cur {
		t.Fatal("a code with a space in it")
	}
	if _, ok, used := watchtower.TotpCheck(key, c, now, cur); ok || !used {
		t.Fatal("a code was accepted twice")
	}
	if _, ok, _ := watchtower.TotpCheck(key, "12345", now, 0); ok {
		t.Fatal("5 digits")
	}
	if got := twoStepKeyText(key); got != "GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ" {
		t.Fatalf("key text %q", got)
	}
	uri := twoStepURI(key, "Sam", "castlekeep.example")
	if uri != "otpauth://totp/Castlekeep:Sam@castlekeep.example?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Castlekeep" {
		t.Fatalf("uri %q", uri)
	}
	q, err := qrEncode([]byte(uri))
	if err != nil {
		t.Fatal(err)
	}
	if back, err := qrRead(q); err != nil || string(back) != uri {
		t.Fatalf("QR code: %q %v", back, err)
	}
}
