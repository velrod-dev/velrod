package metrics

import (
	"testing"
	"time"
)

func TestProblemAt(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	const overdue = "Velrod reads it every 15 seconds, but hasn't lately: its worker may have stopped."
	for _, tt := range []struct {
		name      string
		h         Health
		collected bool
		want      string
	}{
		{"read lately", Health{ReadAt: now.Add(-45 * time.Second)}, true, ""},
		{"overdue", Health{ReadAt: now.Add(-46 * time.Second)}, true, overdue},
		// What failed says more than that the reads stopped
		{"failing", Health{ReadAt: now.Add(-time.Hour), Problem: "Velrod couldn't log in to worker-1."}, true, "Velrod couldn't log in to worker-1."},
		// Velrod doesn't read it now, which the page says instead
		{"not read now", Health{ReadAt: now.Add(-time.Hour)}, false, ""},
		{"never read", Health{}, true, ""},
	} {
		if got := tt.h.ProblemAt(tt.collected, now); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
	if got := (ClusterState{ReadAt: now.Add(-4 * time.Minute)}).ProblemAt(true, now); got != "Velrod reads it every minute, but hasn't lately: its worker may have stopped." {
		t.Errorf("cluster: %q", got)
	}
}
