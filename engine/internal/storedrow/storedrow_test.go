package storedrow

import "testing"

func TestFromDatabase(t *testing.T) {
	got, err := fromDatabase([]byte(`{"weight_g": 3, "created_at": "2026-01-02T05:04:05.678999+02:00", "deleted_at": null, "source_created_at": "as it was", "metadata": {"created_at": "2026-01-02T05:04:05.678999+02:00"}}`))
	want := `{"createdAt":"2026-01-02T03:04:05.678Z","deletedAt":null,"metadata":{"created_at": "2026-01-02T05:04:05.678999+02:00"},"sourceCreatedAt":"as it was","weightG":3}`
	if err != nil {
		t.Fatal(err)
	}
	if a, b := string(got), want; a != b && a != `{"createdAt":"2026-01-02T03:04:05.678Z","deletedAt":null,"metadata":{"created_at":"2026-01-02T05:04:05.678999+02:00"},"sourceCreatedAt":"as it was","weightG":3}` {
		t.Fatalf("got %s\nwant %s", a, b)
	}
}
