package torrent

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
	"testing"
)

func TestInfoHash(t *testing.T) {
	info := "d6:lengthi12e4:name5:a.mkv12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaae"
	raw := "d8:announce20:http://t/announce/ab4:info" + info + "e"
	sum := sha1.Sum([]byte(info))
	got, err := InfoHash([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if want := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if _, err := InfoHash([]byte("not a torrent")); err == nil {
		t.Fatal("expected error")
	}
}

func TestInfoHashRejectsCraftedInput(t *testing.T) {
	for name, raw := range map[string]string{
		"huge length":     "d4:info9223372036854775807:x",
		"length past end": "d4:info5:abe",
		"deep nesting":    "d4:info" + strings.Repeat("l", 100000),
	} {
		if _, err := InfoHash([]byte(raw)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
