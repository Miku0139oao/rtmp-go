package db

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(t.TempDir() + "/webhooks.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestWebhookCRUD(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)

	if n, err := d.CountWebhooks(ctx); err != nil || n != 0 {
		t.Fatalf("initial count = %d err=%v, want 0", n, err)
	}
	if _, err := d.GetWebhook(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetWebhook missing: err=%v, want ErrNotFound", err)
	}

	created, err := d.CreateWebhook(ctx, &AlertWebhook{
		Name: "Ops", Kind: "generic", URL: "https://hooks.example.com/a",
		Secret: "sig", Events: []string{"ingest.disconnected", "relay.retry_exhausted"}, IsEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
	if created.ID == 0 || created.Name != "Ops" || created.Kind != "generic" || created.URL != "https://hooks.example.com/a" ||
		created.Secret != "sig" || !created.IsEnabled || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("created = %+v", created)
	}
	if want := []string{"ingest.disconnected", "relay.retry_exhausted"}; !reflect.DeepEqual(created.Events, want) {
		t.Fatalf("created events = %v, want %v", created.Events, want)
	}

	// A webhook with nil events stores an empty array (round-trips as []).
	empty, err := d.CreateWebhook(ctx, &AlertWebhook{Name: "Empty", Kind: "discord", URL: "https://discord.com/api/webhooks/1/t", Events: nil, IsEnabled: false})
	if err != nil {
		t.Fatalf("CreateWebhook empty: %v", err)
	}
	if empty.Events == nil || len(empty.Events) != 0 {
		t.Fatalf("empty events = %#v, want empty non-nil slice", empty.Events)
	}

	got, err := d.GetWebhook(ctx, created.ID)
	if err != nil || got.Name != "Ops" {
		t.Fatalf("GetWebhook: %+v err=%v", got, err)
	}

	list, err := d.ListWebhooks(ctx)
	if err != nil || len(list) != 2 || list[0].ID != created.ID || list[1].ID != empty.ID {
		t.Fatalf("ListWebhooks = %+v err=%v", list, err)
	}

	// Event-subscribed lookup only returns enabled webhooks subscribed to event.
	for _, ev := range []string{"ingest.disconnected", "relay.retry_exhausted"} {
		subs, err := d.ListEnabledWebhooksForEvent(ctx, ev)
		if err != nil || len(subs) != 1 || subs[0].ID != created.ID {
			t.Fatalf("ListEnabledWebhooksForEvent(%q) = %+v err=%v", ev, subs, err)
		}
	}
	if subs, err := d.ListEnabledWebhooksForEvent(ctx, "ingest.stalled"); err != nil || len(subs) != 0 {
		t.Fatalf("ListEnabledWebhooksForEvent(ingest.stalled) = %+v err=%v, want none", subs, err)
	}

	// Update all mutable fields; kind is not part of the update statement.
	created.Name = "Ops 2"
	created.URL = "https://hooks.example.com/b"
	created.Secret = ""
	created.Events = []string{"tls.reload_failed"}
	created.IsEnabled = false
	updated, err := d.UpdateWebhook(ctx, created)
	if err != nil {
		t.Fatalf("UpdateWebhook: %v", err)
	}
	if updated.Name != "Ops 2" || updated.URL != "https://hooks.example.com/b" || updated.Secret != "" ||
		!reflect.DeepEqual(updated.Events, []string{"tls.reload_failed"}) || updated.IsEnabled || updated.Kind != "generic" {
		t.Fatalf("updated = %+v", updated)
	}
	if updated.UpdatedAt.Before(created.CreatedAt) {
		t.Fatalf("updated_at %v before created_at %v", updated.UpdatedAt, created.CreatedAt)
	}
	if subs, _ := d.ListEnabledWebhooksForEvent(ctx, "tls.reload_failed"); len(subs) != 0 {
		t.Fatalf("disabled webhook returned by ListEnabledWebhooksForEvent: %+v", subs)
	}

	if _, err := d.UpdateWebhook(ctx, &AlertWebhook{ID: 9999, Name: "x", Kind: "generic"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateWebhook missing: err=%v, want ErrNotFound", err)
	}

	if err := d.DeleteWebhook(ctx, created.ID); err != nil {
		t.Fatalf("DeleteWebhook: %v", err)
	}
	if err := d.DeleteWebhook(ctx, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteWebhook missing: err=%v, want ErrNotFound", err)
	}
	if n, _ := d.CountWebhooks(ctx); n != 1 {
		t.Fatalf("count after delete = %d, want 1", n)
	}
}
