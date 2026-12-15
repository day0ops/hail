package evidence

import "time"

// windowSpan is the sliding window behind every rate and split.
const windowSpan = 60 * time.Second

type sample[T any] struct {
	at time.Time
	v  T
}

// window holds the values seen in the last windowSpan, oldest first. Adds
// arrive in stream order, so timestamps are non-decreasing.
type window[T any] struct {
	items []sample[T]
}

// add records v at at, unless at already lies outside the window.
func (w *window[T]) add(now, at time.Time, v T) {
	if at.Before(now.Add(-windowSpan)) {
		return
	}
	w.items = append(w.items, sample[T]{at: at, v: v})
	w.prune(now)
}

// values returns the values inside the window at now.
func (w *window[T]) values(now time.Time) []T {
	w.prune(now)
	out := make([]T, len(w.items))
	for i, s := range w.items {
		out[i] = s.v
	}
	return out
}

func (w *window[T]) prune(now time.Time) {
	cut := now.Add(-windowSpan)
	i := 0
	for i < len(w.items) && w.items[i].at.Before(cut) {
		i++
	}
	w.items = w.items[i:]
}
