package omniflux

import (
	"context"
	"errors"
	"log/slog"
	"slices"
)

// Operation is a named, typed capability. Its implementation is shared by
// local callers, HTTP bindings and optional protocol adapters.
type Operation[In, Out any] struct {
	name, description string
	checks            []func(Context, In) error
	run               func(Context, In) (Out, error)
}

// Define creates an operation without publishing it to any transport.
func Define[In, Out any](name, description string, fn func(context.Context, In) (Out, error)) Operation[In, Out] {
	if fn == nil {
		panic("omniflux: operation requires a name and implementation")
	}
	return DefineContext(name, description, func(c Context, in In) (Out, error) {
		return fn(c, in)
	})
}

// DefineContext creates an operation that receives the same Context as
// native middleware. Request is nil for local and non-HTTP invocations.
func DefineContext[In, Out any](name, description string, fn func(Context, In) (Out, error)) Operation[In, Out] {
	if name == "" || fn == nil {
		panic("omniflux: operation requires a name and implementation")
	}
	return Operation[In, Out]{name: name, description: description, run: fn}
}

// Name returns the operation's stable public identifier.
func (op Operation[In, Out]) Name() string { return op.name }

// Description returns the description used by discovery adapters.
func (op Operation[In, Out]) Description() string { return op.description }

// Call executes locally and preserves the original errors for trusted callers.
func (op Operation[In, Out]) Call(ctx context.Context, in In) (Out, error) {
	return op.call(FromContext(withTrace(ctx, nil)), in)
}

// Keep the context concrete throughout the native invocation.
func (op Operation[In, Out]) call(call Context, in In) (Out, error) {
	if err := call.Err(); err != nil {
		var zero Out
		return zero, err
	}
	call.operation = op.name
	if len(op.checks) > 0 && call.values == nil {
		call.initValues()
	}
	for _, check := range op.checks {
		if err := check(call, in); err != nil {
			var zero Out
			return zero, err
		}
	}
	return op.run(call, in)
}

// Check returns a new operation with a precondition applied to every
// invocation, including local and stdio calls. Checks run in declaration order.
func (op Operation[In, Out]) Check(check func(context.Context, In) error) Operation[In, Out] {
	if check == nil {
		panic("omniflux: nil check")
	}
	return op.CheckContext(func(c Context, in In) error { return check(c, in) })
}

// CheckContext adds a precondition that shares request-local values with
// the operation and any preceding native middleware.
func (op Operation[In, Out]) CheckContext(check func(Context, In) error) Operation[In, Out] {
	if check == nil {
		panic("omniflux: nil check")
	}
	op.checks = append(slices.Clip(op.checks), check)
	return op
}

// InvalidInput is a validation message safe to disclose to remote callers.
type InvalidInput string

func (e InvalidInput) Error() string { return string(e) }

var internalError = errors.New("internal server error")

// Invoke executes at a protocol boundary. It discards partial output on
// error and exposes only validation and context errors to remote callers.
func (op Operation[In, Out]) Invoke(ctx context.Context, in In) (Out, error) {
	return op.invoke(FromContext(withTrace(ctx, nil)), in)
}

func (op Operation[In, Out]) invoke(ctx Context, in In) (Out, error) {
	out, err := op.call(ctx, in)
	if err == nil {
		return out, nil
	}
	var zero Out
	var invalid InvalidInput
	switch {
	case errors.As(err, &invalid):
		return zero, invalid
	case errors.Is(err, context.DeadlineExceeded):
		return zero, context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return zero, context.Canceled
	default:
		slog.ErrorContext(ctx, "operation failed", traceField, ctx.TraceID(), "operation", op.name, "error", err)
		return zero, internalError
	}
}
