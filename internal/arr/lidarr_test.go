package arr

import "testing"

// Lidarr holds a release back for its delay profile with downloadAllowed
// still true; the flag must survive decoding.
func TestDecodeDelayedDecision(t *testing.T) {
	ds, err := decodeDecisions([]byte(`[{"approved":false,"rejected":false,"temporarilyRejected":true,"downloadAllowed":true,"rejections":[{"reason":"Waiting for better quality","type":"temporary"}]}]`))
	if err != nil || len(ds) != 1 || !ds[0].TemporarilyRejected || len(ds[0].Rejections) != 1 {
		t.Fatalf("%+v, %v", ds, err)
	}
}
