package db

import "testing"

func TestReorderPromotesPendingRowsAndPreservesUnseenPriority(t *testing.T) {
	d := openTestDB(t)
	for _, item := range []struct {
		key, library, status string
		position, skipped    int
	}{
		{"a", "Movies", "pending", 1, 0}, {"d", "Movies", "pending", 2, 0}, {"b", "Movies", "retry", 0, 0}, {"c", "Movies", "pending", 0, 0},
		{"foreign", "Series", "pending", 0, 0}, {"blocked", "Movies", "skipped", 0, 1}, {"done", "Movies", "complete", 0, 0},
	} {
		if _, err := d.sql.Exec(`INSERT INTO items(server_id,item_key,rating_key,library,title,kind,status,priority_pos,skipped,next_retry_at) VALUES('srv1',?,?,?,?,'movie',?,?,?,123456789)`, item.key, item.key, item.library, item.key, item.status, item.position, item.skipped); err != nil {
			t.Fatal(err)
		}
	}
	count, err := d.ReorderPriority("srv1", []string{"c", "b", "c", "foreign", "blocked", "done"}, []string{"Movies"})
	if err != nil || count != 2 {
		t.Fatalf("reorder: %d %v", count, err)
	}
	for key, want := range map[string]int{"c": 1, "b": 2, "a": 3, "d": 4, "foreign": 0, "blocked": 0, "done": 0} {
		item, err := d.GetItem("srv1", key)
		if err != nil || item == nil || item.PriorityPos != want {
			t.Fatalf("%s: %+v %v; want position %d", key, item, err, want)
		}
		if key == "b" && (item.Status != "retry" || item.NextRetryAt != 123456789) {
			t.Fatal("reordering bypassed retry readiness")
		}
	}
}
