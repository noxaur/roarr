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
	got, err := IDs([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if want := hex.EncodeToString(sum[:]); len(got) != 1 || got[0] != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if _, err := IDs([]byte("not a torrent")); err == nil {
		t.Fatal("expected error")
	}
}

func TestNestingLimit(t *testing.T) {
	torrent := func(lists int) []byte {
		return []byte("d4:infod1:x" + strings.Repeat("l", lists) + "i1e" + strings.Repeat("e", lists+2))
	}
	if _, err := IDs(torrent(maxDepth - 1)); err != nil {
		t.Fatalf("at nesting limit: %v", err)
	}
	if _, err := IDs(torrent(maxDepth)); err == nil {
		t.Error("accepted a complete value beyond the nesting limit")
	}
}

func TestInfoHashRejectsCraftedInput(t *testing.T) {
	for name, raw := range map[string]string{
		"integer info":    "d4:infoi7ee",
		"string info":     "d4:info3:abce",
		"huge length":     "d4:info9223372036854775807:x",
		"length past end": "d4:info5:abe",
		"unclosed lists":  "d4:info" + strings.Repeat("l", 100000),
	} {
		if _, err := IDs([]byte(raw)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestBEP52IDs(t *testing.T) {
	for _, tc := range []struct{ info, want string }{
		{"d9:file treede12:meta versioni2ee", "5053920e3208f7775300ebc7a137726a4e6a2081"},
		{"d9:file treede12:meta versioni2e6:pieces20:aaaaaaaaaaaaaaaaaaaae", "ec65a1516c679c4ae31d618fe8288cf9f9a2bef6|00b6baa7229ead3bff48b434f3b3d18cc4503965"},
	} {
		ids, err := IDs([]byte("d4:info" + tc.info + "e"))
		if err != nil || strings.Join(ids, "|") != tc.want {
			t.Fatalf("IDs=%v err=%v", ids, err)
		}
	}
}
