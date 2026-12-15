package concurrentloop

import (
	"io"
	"time"
)

//////
// Consts, vars and types.
//////

// Func allows to specify message's options.
type Func func(o Option) Option

// Option for the concurrent loop.
type Option struct {
	// BatchSize is the size of the batch.
	BatchSize int

	// FailFast cancels sibling workers as soon as any worker encounters an error.
	FailFast bool

	// The max amount of results to collect before
	Limit int

	// RandomDelayTimeDuration is the unit of the duration (Second, Millisecond, etc.)
	RandomDelayTimeDuration time.Duration

	// RandomDelayTimeMax is the upper limit.
	RandomDelayTimeMax int

	// RandomDelayTimeMin is the lower limit.
	RandomDelayTimeMin int

	// RedactItemInError omits raw item values and map keys from error messages.
	RedactItemInError bool

	// RemoveZeroValues indicates whether to remove zero values from the results.
	RemoveZeroValues bool

	// WaitOnCancel waits for all launched workers to exit before returning on cancellation.
	WaitOnCancel bool

	// Writer is an optional writer to write results to.
	Writer io.Writer
}

//////
// Built-in options.
//////

// WithBatchSize sets the size of the batch.
func WithBatchSize(concurrency int) Func {
	return func(o Option) Option {
		o.BatchSize = concurrency

		return o
	}
}

// WithRemoveZeroValues if set to true removes zero values from the results.
func WithRemoveZeroValues(remove bool) Func {
	return func(o Option) Option {
		o.RemoveZeroValues = remove

		return o
	}
}

// WithLimit sets the max amount of results to collect before stopping the loop.
func WithLimit(limit int) Func {
	return func(o Option) Option {
		o.Limit = limit

		return o
	}
}

// WithRandomDelayTime sets the random delay time between each iteration.
func WithRandomDelayTime(minDelay, maxDelay int, d time.Duration) Func {
	return func(o Option) Option {
		o.RandomDelayTimeMax = maxDelay

		o.RandomDelayTimeMin = minDelay

		o.RandomDelayTimeDuration = d

		return o
	}
}

// WithWriter sets a writer to write results to.
func WithWriter(w io.Writer) Func {
	return func(o Option) Option {
		o.Writer = w

		return o
	}
}

// WithWaitOnCancel controls whether Map/MapM wait for all launched workers to
// exit before returning when ctx is canceled.
func WithWaitOnCancel(wait bool) Func {
	return func(o Option) Option {
		o.WaitOnCancel = wait

		return o
	}
}

// WithFailFast controls whether sibling workers are canceled when any worker
// returns an error.
func WithFailFast(failFast bool) Func {
	return func(o Option) Option {
		o.FailFast = failFast

		return o
	}
}

// WithRedactItemInError controls whether item values and map keys are omitted
// from error messages.
func WithRedactItemInError(redact bool) Func {
	return func(o Option) Option {
		o.RedactItemInError = redact

		return o
	}
}
