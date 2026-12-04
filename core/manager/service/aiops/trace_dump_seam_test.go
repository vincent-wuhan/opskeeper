package aiops

// trace_dump_seam_store_test.go — end-to-end read path through the
// SINK wave's gorm repo: a stored ai_call_dumps row, read through the
// ServiceDumpReader adapter and gated by the service, comes back as
// the DumpView the drawer renders. Uses the same in-memory SQLite
// pattern as the store package's own tests.
//
// The store package's CallDumpRepo (SINK wave, tasks 2.2/2.3) is a
// write-side repo (dumpsink.Repo: Insert/DeleteExpired/CountBySession)
// and carries no read method yet — the read path is exactly what this
// wave's seam expects it to grow. Until the integrator lands it, a
// thin local wrapper projects the row through the seam's contract;
// when the repo grows ReadByMessageID natively, the wrapper is
// deleted and the repo satisfies dumpReadRepo directly.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	managerdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

func newDumpStore(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	if err := managerdata.Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db
}

// storeDumpReadRepo is the stop-gap read half of the SINK wave's
// CallDumpRepo (see the file comment). Deleted once the repo itself
// grows ReadByMessageID — until then it keeps the seam's contract
// exercised end-to-end against the real table.
type storeDumpReadRepo struct {
	db *gorm.DB
}

func (r storeDumpReadRepo) ReadByMessageID(ctx context.Context, messageID string) (*model.CallDump, error) {
	var row model.CallDump
	err := r.db.WithContext(ctx).Where("message_id = ?", messageID).Order("ts ASC").First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.ErrNotFound
		}
		return nil, err
	}
	return &row, nil
}

func TestDumpSeam_ReadThroughStoreRepo(t *testing.T) {
	db := newDumpStore(t)
	repo := managerdata.NewCallDumpRepo(db)
	ts := time.Now().UTC()
	payload := `{"model":"gpt-4o","messages":[[]]}`
	if err := repo.Insert(context.Background(), &model.CallDump{
		ID:            "d1",
		Source:        model.DumpSourceChat,
		SessionID:     "s1",
		MessageID:     strPtr("m1"),
		TS:            ts,
		Provider:      "openai",
		Model:         "gpt-4o",
		URL:           "https://api.openai.com/v1/chat/completions",
		Status:        model.DumpStatusOK,
		PayloadBytes:  int64(len(payload)),
		PayloadSha256: "abc123",
		Payload:       &payload,
		ExpiresAt:     ts.Add(7 * 24 * time.Hour),
	}); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	reader := NewServiceDumpReader(storeDumpReadRepo{db: db})
	view, err := reader.ReadByMessageID(context.Background(), "m1")
	if err != nil {
		t.Fatalf("ReadByMessageID: %v", err)
	}
	if view.DumpID != "d1" || view.SessionID != "s1" {
		t.Fatalf("view = %+v", view)
	}
	// The inline payload must survive the row→view projection verbatim.
	if view.Payload == nil || *view.Payload != payload {
		t.Errorf("payload = %v, want the stored body", view.Payload)
	}
	if view.TransportMeta == nil || view.TransportMeta.URL == "" {
		t.Errorf("transport meta = %+v", view.TransportMeta)
	}

	// Missing row → the one indistinguishable unavailable error.
	if _, err := reader.ReadByMessageID(context.Background(), "nope"); err != ErrDumpUnavailable {
		t.Fatalf("err = %v, want ErrDumpUnavailable", err)
	}
}
