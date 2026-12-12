package omniflux_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	flux "github.com/herlanai/omniflux"
)

func TestOperationChecks(t *testing.T) {
	calls := 0
	double := flux.Define("double", "Double a number", func(_ context.Context, n int) (int, error) {
		calls++
		return 2 * n, nil
	})
	positive := double.Check(func(_ context.Context, n int) error {
		if n <= 0 {
			return flux.InvalidInput("positive value required")
		}
		return nil
	})
	bounded := positive.Check(func(_ context.Context, n int) error {
		if n > 10 {
			return flux.InvalidInput("too large")
		}
		return nil
	})
	ctx := t.Context()
	if got, err := double.Call(ctx, -1); err != nil || got != -2 {
		t.Fatal(got, err)
	}
	if got, err := positive.Call(ctx, 11); err != nil || got != 22 {
		t.Fatal(got, err)
	}
	if _, err := bounded.Invoke(ctx, -1); err != flux.InvalidInput("positive value required") {
		t.Fatal(err)
	}
	if _, err := bounded.Invoke(ctx, 11); err != flux.InvalidInput("too large") {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := bounded.Call(canceled, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected only two executions, got %d", calls)
	}
}

func TestOperationErrorBoundary(t *testing.T) {
	private := errors.New("private details")
	op := flux.Define("lookup", "Find a record", func(_ context.Context, err error) (string, error) {
		return "partial result", fmt.Errorf("dependency: %w", err)
	})
	if got, err := op.Call(t.Context(), private); got != "partial result" || !errors.Is(err, private) {
		t.Fatal(got, err)
	}
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{private, "internal server error"},
		{flux.InvalidInput("bad key"), "bad key"},
		{context.Canceled, "context canceled"},
		{context.DeadlineExceeded, "context deadline exceeded"},
	} {
		got, err := op.Invoke(t.Context(), tc.cause)
		if got != "" || err == nil || err.Error() != tc.want {
			t.Fatal(got, err)
		}
	}
}
