package handler

import (
	"context"
	"log/slog"
	"time"
)

// Sweep je jedno kolo údržby: vrátí do fronty joby bez heartbeatu
// a provede retenci fotek a výsledků.
func (a *API) Sweep(ctx context.Context) {
	now := a.now()

	reaped, err := a.store.ReapStale(ctx, now.Add(-a.cfg.JobLease), a.cfg.MaxAttempts)
	if err != nil {
		slog.Error("návrat jobů bez heartbeatu selhal", "err", err)
	}
	for i := range reaped {
		j := &reaped[i]
		slog.Warn("job bez heartbeatu", "job", j.ID, "type", j.Type, "status", j.Status, "attempts", j.Attempts)
		a.afterTerminal(ctx, j)
	}

	paths, err := a.store.ExpireResults(ctx, now.Add(-a.cfg.RenderRetention))
	if err != nil {
		slog.Error("retence výsledků selhala", "err", err)
	} else if len(paths) > 0 {
		removeFiles(paths)
		slog.Info("výsledky po retenci smazány", "count", len(paths))
	}

	// Pojistka: identita, u které se trénink nikdy nespustil, nesmí
	// držet všechny fotky donekonečna.
	ids, err := a.store.FacesForPhotoRetention(ctx, now.Add(-a.cfg.PhotoRetention))
	if err != nil {
		slog.Error("retence fotek selhala", "err", err)
	}
	for _, id := range ids {
		a.prunePhotos(ctx, id)
	}
}

// RunSweeper pouští Sweep periodicky, dokud neskončí ctx.
func (a *API) RunSweeper(ctx context.Context) {
	a.Sweep(ctx)
	t := time.NewTicker(a.cfg.SweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.Sweep(ctx)
		}
	}
}
