// usage_observation_adapters.go bridges the ai-observability observation
// query surface (tasks 2.1 / 3.1 / 3.3 / 3.4) onto the store's read methods.
//
// The service layer defines its own read ports (SessionRowReader /
// ProviderHealthReader / ProviderRegistry) with by-value mirrored shapes —
// the same architecture rule the trace and dump seams follow: the service
// never imports the store, so the composition root is the one place both
// shapes are visible and the mapping is mechanical, field for field.
package main

import (
	"context"
	"time"

	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/domains/llmpig"
	managersvcaiops "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// usageObservationSessionReader adapts UsageRecordRepo.ListSessionRows onto
// svc.SessionRowReader. Store and service SessionFilter shapes are
// field-identical (From/To/Session/Source plus the service-side
// Provider/Model narrowing the store applies in its WHERE), so the filter
// converts field for field.
type usageObservationSessionReader struct {
	repo *manageraiopsdata.UsageRecordRepo
}

func (r usageObservationSessionReader) ListSessionRows(ctx context.Context, f managersvcaiops.SessionFilter) ([]managersvcaiops.SessionRow, error) {
	rows, err := r.repo.ListSessionRows(ctx, manageraiopsdata.SessionFilter{
		From:           f.From,
		To:             f.To,
		Session:        f.Session,
		SessionPresent: f.SessionPresent,
		Source:         f.Source,
	})
	if err != nil {
		return nil, err
	}
	out := make([]managersvcaiops.SessionRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, managersvcaiops.SessionRow{
			SessionID:       row.SessionID,
			RouteID:         row.RouteID,
			Source:          row.Source,
			UserID:          row.UserID,
			ConsumerKey:     row.ConsumerKey,
			TaskID:          row.TaskID,
			ProviderID:      row.ProviderID,
			ModelRequested:  row.ModelRequested,
			ModelServed:     row.ModelServed,
			InputTokens:     row.InputTokens,
			OutputTokens:    row.OutputTokens,
			CacheReadTokens: row.CacheReadTokens,
			CacheWriteTokens: row.CacheWriteTokens,
			ReasoningTokens: row.ReasoningTokens,
			CostReportedUSD: row.CostReportedUSD,
			CostComputedUSD: row.CostComputedUSD,
			TTFTMs:          row.TTFTMs,
			TotalMs:         row.TotalMs,
			Status:          row.Status,
			ErrorClass:      row.ErrorClass,
			Incomplete:      row.Incomplete,
			TS:              row.TS,
		})
	}
	return out, nil
}

// usageObservationHealthReader adapts UsageRecordRepo's three read methods onto
// svc.ProviderHealthReader. The store's model.ProviderHealthState and the
// service's ProviderHealthState are field-identical, so the state maps
// struct for struct.
type usageObservationHealthReader struct {
	repo *manageraiopsdata.UsageRecordRepo
}

func (r usageObservationHealthReader) ListProviderIDs(ctx context.Context, from, to time.Time) ([]string, error) {
	return r.repo.ListProviderIDs(ctx, from, to)
}

func (r usageObservationHealthReader) ListProviderWindowRows(ctx context.Context, providerID string, from, to time.Time) ([]managersvcaiops.ProviderWindowRow, error) {
	rows, err := r.repo.ListProviderWindowRows(ctx, providerID, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]managersvcaiops.ProviderWindowRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, managersvcaiops.ProviderWindowRow(row))
	}
	return out, nil
}

func (r usageObservationHealthReader) GetProviderHealthState(ctx context.Context, providerID string) (*managersvcaiops.ProviderHealthState, error) {
	st, err := r.repo.GetProviderHealthState(ctx, providerID)
	if err != nil {
		return nil, err
	}
	out := managersvcaiops.ProviderHealthState(*st)
	return &out, nil
}

func (r usageObservationHealthReader) UpsertProviderHealthState(ctx context.Context, st *managersvcaiops.ProviderHealthState) error {
	inner := aiopsmodel.ProviderHealthState(*st)
	return r.repo.UpsertProviderHealthState(ctx, &inner)
}


// usageObservationRegistry adapts the model picker's CatalogView onto
// svc.ProviderRegistry (task 3.4): the ledger's provider_id reads against
// the same directory the picker shows, and providers renamed or removed
// from the directory keep their ledger rows readable (archived).
type usageObservationRegistry struct {
	view *llmpig.CatalogView
}

func (r usageObservationRegistry) Providers() []managersvcaiops.ProviderRegistryEntry {
	infos := r.view.Providers()
	out := make([]managersvcaiops.ProviderRegistryEntry, 0, len(infos))
	for _, p := range infos {
		out = append(out, managersvcaiops.ProviderRegistryEntry{ID: p.ID, Label: p.Label, Model: p.Model})
	}
	return out
}
