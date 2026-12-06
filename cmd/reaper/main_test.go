package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/d0nj/runlet/internal/orchestrator"
)

type fakeSweeper struct {
	result orchestrator.SweepResult
	err    error
}

func (f *fakeSweeper) Sweep(ctx context.Context) (orchestrator.SweepResult, error) {
	return f.result, f.err
}

func TestReaperHandler(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("success", func(t *testing.T) {
		h := newHandler(&fakeSweeper{
			result: orchestrator.SweepResult{
				TerminatedInstances: []string{"i-1"},
				DeletedParameters:   []string{"/runlet/jit/i-1"},
			},
		}, logger)
		if err := h.Handle(context.Background(), json.RawMessage(`{}`)); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("propagates error", func(t *testing.T) {
		wantErr := errors.New("sweep failed")
		h := newHandler(&fakeSweeper{err: wantErr}, logger)
		if err := h.Handle(context.Background(), json.RawMessage(`{}`)); !errors.Is(err, wantErr) {
			t.Fatalf("got err %v, want %v", err, wantErr)
		}
	})
}
