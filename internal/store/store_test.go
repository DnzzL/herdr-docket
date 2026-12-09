package store_test

import (
	"path/filepath"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/store"
	"github.com/DnzzL/herdr-docket/internal/task"
)

func TestEventStreamKeepsOnlyTheLastOnesPerRepo(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.Do(ctx, func(x *store.Tx) error {
		for i := range store.EventsKept + 100 {
			if err := x.AddEvent(task.Event{Repo: "/a", Task: "A-1", Round: i}); err != nil {
				return err
			}
		}
		return x.AddEvent(task.Event{Repo: "/b", Task: "B-1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Do(ctx, func(x *store.Tx) error {
		a, _ := x.Events("/a", 0)
		b, _ := x.Events("/b", 0)
		last, _ := x.LastEvent("/a")
		if len(a) != store.EventsKept || a[len(a)-1].ID != last || a[len(a)-1].Round != store.EventsKept+99 || len(b) != 1 {
			t.Errorf("kept %d (last %d) and %d", len(a), last, len(b))
		}
		return nil
	})
}
