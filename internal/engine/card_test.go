package engine

import (
	"context"
	"reflect"
	"testing"
)

func TestAuditDetailCarriesTheCard(t *testing.T) {
	const card = "22222222-2222-4222-8222-222222222222"

	withCard := withCardDetail(WithAssistantCard(context.Background(), card), map[string]any{"state": "queued"})
	want := map[string]any{"state": "queued", "via": "assistant", "assistant_card": card}
	if !reflect.DeepEqual(withCard, want) {
		t.Errorf("detail with a card = %v, want %v", withCard, want)
	}

	without := withCardDetail(context.Background(), map[string]any{"state": "queued"})
	if !reflect.DeepEqual(without, map[string]any{"state": "queued"}) {
		t.Errorf("detail without a card = %v, want it unchanged", without)
	}

	empty := withCardDetail(WithAssistantCard(context.Background(), ""), map[string]any{})
	if len(empty) != 0 {
		t.Errorf("detail with an empty card = %v, want it unchanged", empty)
	}
}
