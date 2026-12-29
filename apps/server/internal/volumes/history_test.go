package volumes

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A volume's history has the latest reading of each step, for a week, and goes with what it held
func TestHistory(t *testing.T) {
	l := newLab(t)
	m, err := l.add(t, l.taker, New{Path: "/data", Node: l.node("w-1")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// On the hour, so which readings share a step is known
	now := time.Now().Truncate(time.Hour)
	for ago, used := range map[time.Duration]int64{8 * 24 * time.Hour: 1, 6 * 24 * time.Hour: 10, 23 * time.Hour: 20, 50 * time.Minute: 30, 45 * time.Minute: 40, 5 * time.Minute: 50} {
		if err := l.store.holds(ctx, m.Volume, used, nil, now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	// Reading it forgets what's older than a week
	if err := l.store.holds(ctx, m.Volume, 60, nil, now); err != nil {
		t.Fatal(err)
	}
	for r, want := range map[Range][]int64{"1h": {40, 50, 60}, "6h": {40, 50, 60}, "24h": {20, 40, 50, 60}, "7d": {10, 20, 50, 60}} {
		h, err := l.store.History(ctx, m.Volume, r, now)
		var got []int64
		for _, reading := range h.Readings {
			got = append(got, reading.Used)
		}
		if err != nil || !slices.Equal(got, want) || !h.To.Equal(now) {
			t.Errorf("%s: %v, want %v, %v", r, got, want, err)
		}
	}
	count := func() (n int) {
		t.Helper()
		if err := l.pool.QueryRow(ctx, `SELECT count(*) FROM volume_samples`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 6 {
		t.Errorf("%d readings kept, want 6", n)
	}
	if _, err := l.store.History(ctx, m.Volume, "30d", now); !errors.Is(err, ErrUnknownRange) {
		t.Errorf("a month: %v", err)
	}
	if _, err := l.store.History(ctx, uuid.New(), "1h", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("no volume: %v", err)
	}
	if err := WentWithNode(ctx, l.pool, *l.node("w-1")); err != nil || count() != 0 {
		t.Errorf("once its node went: %d readings, %v", count(), err)
	}
}
