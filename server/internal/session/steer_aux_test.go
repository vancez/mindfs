package session

import (
	"context"
	"testing"
	"time"

	rootfs "mindfs/server/internal/fs"
)

func TestSteerUserAuxPersistenceAndCompaction(t *testing.T) {
	ctx := context.Background()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	manager := NewManager(root)

	created, err := manager.Create(ctx, CreateInput{
		Type: TypeChat,
		Name: "Steer Persistence",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "initial question", "codex", "", "", ""); err != nil {
		t.Fatalf("add user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "agent", "line 1\nline 2", "codex", "", "", ""); err != nil {
		t.Fatalf("add agent exchange: %v", err)
	}

	ts := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	auxEntry := ExchangeAux{
		Seq:  2,
		Line: 1,
		SteerUser: &SteerUserAux{
			ID:        "steer-1",
			Content:   "actually keep it concise",
			Status:    "sent",
			Timestamp: ts,
			Selection: &ExchangeSelection{
				Items: []ExchangeSelectionItem{
					{
						FilePath:  "server/main.go",
						StartLine: 10,
						EndLine:   15,
					},
				},
			},
		},
	}

	if compacted, keep := CompactExchangeAux(auxEntry); !keep || compacted.SteerUser == nil || compacted.SteerUser.ID != "steer-1" {
		t.Fatalf("CompactExchangeAux dropped SteerUser: keep=%v aux=%#v", keep, compacted)
	}
	if err := manager.AddExchangeAux(ctx, created.Key, auxEntry); err != nil {
		t.Fatalf("AddExchangeAux(SteerUser): %v", err)
	}

	reloaded, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("Get reloaded session: %v", err)
	}
	if len(reloaded.Exchanges) != 2 {
		t.Fatalf("exchanges count = %d, want 2 (SteerUser must not allocate a new exchange seq)", len(reloaded.Exchanges))
	}

	auxBySeq, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("GetExchangeAux: %v", err)
	}
	items := auxBySeq[2]
	if len(items) != 1 {
		t.Fatalf("aux[2] len = %d, want 1", len(items))
	}
	got := items[0]
	if got.Line != 1 || got.SteerUser == nil {
		t.Fatalf("unexpected aux entry: %#v", got)
	}
	if got.SteerUser.ID != "steer-1" || got.SteerUser.Content != "actually keep it concise" || got.SteerUser.Status != "sent" {
		t.Fatalf("unexpected SteerUser: %#v", got.SteerUser)
	}
	if got.SteerUser.Selection == nil || len(got.SteerUser.Selection.Items) != 1 || got.SteerUser.Selection.Items[0].FilePath != "server/main.go" {
		t.Fatalf("unexpected Selection: %#v", got.SteerUser.Selection)
	}
}
