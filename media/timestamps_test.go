package media

import (
	"testing"
	"time"
)

// A repository may return timestamps in the driver's zone or in an old JSON
// snapshot's original offset. API consumers must see the same exact UTC instant.
func TestUTCProjections(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"east", "2024-03-01T01:02:03.123456789+05:45", "2024-02-29T19:17:03.123456789Z"},
		{"west", "2025-12-31T23:59:59.000001-03:30", "2026-01-01T03:29:59.000001Z"},
		{"zero-offset", "2026-05-01T12:00:00+00:00", "2026-05-01T12:00:00Z"},
		{"zero-value", "0001-01-01T00:00:00Z", "0001-01-01T00:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, err := time.Parse(time.RFC3339Nano, tc.input)
			if err != nil {
				t.Fatal(err)
			}
			a := Asset{CreatedAt: ts, UpdatedAt: ts.Add(time.Second), Revision: 1}
			var pin Attachment
			pin.pin(a)
			v := a.Summary()
			check := func(name string, got time.Time, delta time.Duration) {
				t.Helper()
				if got.Location() != time.UTC || got.Add(-delta).Format(time.RFC3339Nano) != tc.want {
					t.Errorf("%s = %v, want UTC at %s plus %v", name, got, tc.want, delta)
				}
			}
			check("created_at", v.CreatedAt, 0)
			check("updated_at", v.UpdatedAt, time.Second)
			check("snapshot", pin.Pin.UpdatedAt, time.Second)
			check("expires_at", sessionInfo(UploadSession{ExpiresAt: ts}).ExpiresAt, 0)
			check("run_at", jobInfo(Job{RunAt: ts}).RunAt, 0)
		})
	}
}
