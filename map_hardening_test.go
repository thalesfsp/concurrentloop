// Copyright 2022 The concurrentloop Authors. All rights reserved.
// Use of this source code is governed by a MIT
// license that can be found in the LICENSE file.

package concurrentloop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thalesfsp/customerror/v2"
)

const (
	testFailKey       = "fail"
	testSensitiveOne  = "sensitive-payload-1"
	testSensitiveZero = "sensitive-payload-0"
	testMarkerOne     = "marker-1"
	testMarkerZero    = "marker-0"
)

type hardeningTestError struct {
	Code int
}

func (e *hardeningTestError) Error() string {
	return fmt.Sprintf("hardening error code=%d", e.Code)
}

type unrelatedTestError struct {
	Msg string
}

func (e *unrelatedTestError) Error() string {
	return e.Msg
}

type secretItem struct {
	Label   string
	Payload string
}

func TestErrors_Unwrap(t *testing.T) {
	sentinelA := errors.New("sentinel A")
	sentinelB := errors.New("sentinel B")
	sentinelMissing := errors.New("sentinel missing")
	coded := &hardeningTestError{Code: 42}

	errs := Errors{
		sentinelA,
		customerror.New("wrapped", customerror.WithError(sentinelB)),
		fmt.Errorf("outer: %w", coded),
	}

	if !errors.Is(errs, sentinelA) {
		t.Fatal("expected errors.Is(errs, sentinelA) to be true")
	}

	if !errors.Is(errs, sentinelB) {
		t.Fatal("expected errors.Is(errs, sentinelB) to be true")
	}

	var gotCoded *hardeningTestError
	if !errors.As(errs, &gotCoded) || gotCoded.Code != 42 {
		t.Fatalf("expected errors.As(errs, &coded) with Code=42, got %+v", gotCoded)
	}

	if errors.Is(errs, sentinelMissing) {
		t.Fatal("expected errors.Is(errs, sentinelMissing) to be false")
	}

	if gotUnrelated, ok := errors.AsType[*unrelatedTestError](errs); ok {
		t.Fatalf("expected errors.AsType(errs, *unrelatedTestError) to be false, got %+v", gotUnrelated)
	}

	var emptyErrs Errors
	if errors.Is(emptyErrs, sentinelA) {
		t.Fatal("expected errors.Is on nil Errors to be false")
	}
}

func TestMap_WaitOnCancel_PositiveAndNegative(t *testing.T) {
	t.Run("positive_waits_for_slow_worker_on_cancel", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})

		var workerFinished atomic.Bool

		ctx, cancel := context.WithCancel(t.Context())

		done := make(chan Errors, 1)

		go func() {
			_, errs := Map(ctx, []int{1, 2}, func(_ context.Context, v int) (int, error) {
				if v == 1 {
					close(started)
					<-release
					workerFinished.Store(true)
				}

				return v, nil
			}, WithWaitOnCancel(true), WithBatchSize(2))
			done <- errs
		}()

		<-started
		cancel()

		select {
		case errs := <-done:
			t.Fatalf("Map with WaitOnCancel(true) returned early before worker finished: %v", errs)
		case <-time.After(60 * time.Millisecond):
		}

		close(release)

		select {
		case errs := <-done:
			if !workerFinished.Load() {
				t.Fatal("expected worker to finish before Map returned")
			}

			if !errors.Is(errs, context.Canceled) {
				t.Fatalf("expected context.Canceled in errs, got %v", errs)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Map with WaitOnCancel(true) did not return after worker was released")
		}
	})

	t.Run("negative_default_false_returns_early", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})

		t.Cleanup(func() { close(release) })

		var workerFinished atomic.Bool

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan Errors, 1)

		go func() {
			_, errs := Map(ctx, []int{1, 2}, func(_ context.Context, v int) (int, error) {
				if v == 1 {
					close(started)
					<-release
					workerFinished.Store(true)
				}

				return v, nil
			}, WithBatchSize(2))
			done <- errs
		}()

		<-started
		cancel()

		select {
		case errs := <-done:
			if workerFinished.Load() {
				t.Fatal("expected default WaitOnCancel(false) to return before blocked worker finished")
			}

			if !errors.Is(errs, context.Canceled) {
				t.Fatalf("expected context.Canceled in errs, got %v", errs)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Map with default WaitOnCancel(false) did not return early")
		}
	})
}

func TestMap_FailFast_PositiveAndNegative(t *testing.T) {
	t.Run("positive_cancels_siblings_and_preserves_caller_ctx", func(t *testing.T) {
		siblingStarted := make(chan struct{})
		triggerErr := errors.New("boom")

		var siblingSawCancel atomic.Bool

		results, errs := Map(t.Context(), []int{1, 2}, func(ctx context.Context, v int) (int, error) {
			if v == 1 {
				<-siblingStarted

				return 0, triggerErr
			}

			close(siblingStarted)

			select {
			case <-ctx.Done():
				siblingSawCancel.Store(true)

				return 0, nil
			case <-time.After(2 * time.Second):
				return v, nil
			}
		}, WithFailFast(true), WithWaitOnCancel(true), WithBatchSize(2))

		if !siblingSawCancel.Load() {
			t.Fatal("expected sibling worker to observe cancellation on first error")
		}

		if !errors.Is(errs, triggerErr) {
			t.Fatalf("expected triggerErr in errs, got %v", errs)
		}

		if errors.Is(errs, context.Canceled) {
			t.Fatalf("expected internal FailFast cancel not to surface as context.Canceled, got %v", errs)
		}

		if len(results) != 0 {
			t.Fatalf("expected no non-zero results, got %v", results)
		}
	})

	t.Run("positive_happy_path_succeeds", func(t *testing.T) {
		results, errs := Map(t.Context(), []int{1, 2, 3}, func(_ context.Context, v int) (int, error) {
			return v * 2, nil
		}, WithFailFast(true))
		if errs != nil {
			t.Fatalf("expected nil errs, got %v", errs)
		}

		if !reflect.DeepEqual(results, []int{2, 4, 6}) {
			t.Fatalf("unexpected results: %v", results)
		}
	})

	t.Run("negative_default_false_lets_siblings_finish", func(t *testing.T) {
		var siblingFinished atomic.Bool

		results, errs := Map(t.Context(), []int{1, 2}, func(ctx context.Context, v int) (int, error) {
			if v == 1 {
				return 0, errors.New("item 1 failed")
			}

			time.Sleep(40 * time.Millisecond)

			if ctx.Err() != nil {
				return 0, ctx.Err()
			}

			siblingFinished.Store(true)

			return v * 10, nil
		}, WithBatchSize(2))

		if !siblingFinished.Load() {
			t.Fatal("expected sibling worker to finish when FailFast is false")
		}

		if len(errs) != 1 {
			t.Fatalf("expected 1 error, got %d: %v", len(errs), errs)
		}

		if !reflect.DeepEqual(results, []int{20}) {
			t.Fatalf("expected [20], got %v", results)
		}
	})
}

func TestMap_RedactItemInError_Positive(t *testing.T) {
	items := []secretItem{
		{Label: testMarkerZero, Payload: testSensitiveZero},
		{Label: testMarkerOne, Payload: testSensitiveOne},
	}
	sentinel := errors.New("downstream failure")
	coded := &hardeningTestError{Code: 99}

	_, errs := Map(t.Context(), items, func(_ context.Context, item secretItem) (string, error) {
		if item.Label == testMarkerOne {
			return "", fmt.Errorf("%w: %w", sentinel, coded)
		}

		return "ok", nil
	}, WithRedactItemInError(true))

	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d: %v", len(errs), errs)
	}

	msg := errs.Error()
	if strings.Contains(msg, testSensitiveOne) || strings.Contains(msg, testMarkerOne) {
		t.Fatalf("error message leaked secret payload: %s", msg)
	}

	if !strings.Contains(msg, "failed mapping, on item index 1") {
		t.Fatalf("expected item index in redacted error, got: %s", msg)
	}

	if !errors.Is(errs, sentinel) {
		t.Fatal("expected errors.Is(errs, sentinel) to remain true")
	}

	var gotCoded *hardeningTestError
	if !errors.As(errs, &gotCoded) || gotCoded.Code != 99 {
		t.Fatalf("expected errors.As(errs, &coded) to remain true, got %+v", gotCoded)
	}
}

func TestMap_RedactItemInError_CtxAndDefault(t *testing.T) {
	items := []secretItem{
		{Label: testMarkerZero, Payload: testSensitiveZero},
		{Label: testMarkerOne, Payload: testSensitiveOne},
	}
	sentinel := errors.New("downstream failure")

	t.Run("positive_redacts_semaphore_timeout_message", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()

		_, errs := Map(ctx, items, func(_ context.Context, _ secretItem) (string, error) {
			time.Sleep(80 * time.Millisecond)

			return "ok", nil
		}, WithBatchSize(1), WithRedactItemInError(true))

		msg := errs.Error()
		if strings.Contains(msg, "sensitive-payload") || strings.Contains(msg, "marker-") {
			t.Fatalf("timeout error leaked secret payload: %s", msg)
		}

		if !strings.Contains(msg, "context timeout before mapping item index 1") {
			t.Fatalf("expected redacted timeout index message, got: %s", msg)
		}
	})

	t.Run("positive_redacts_launch_ctx_errored_message", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan Errors, 1)

		go func() {
			_, errs := Map(ctx, items, func(_ context.Context, _ secretItem) (string, error) {
				return "ok", nil
			}, WithRandomDelayTime(1, 2, 50*time.Millisecond), WithRedactItemInError(true))
			done <- errs
		}()

		time.Sleep(25 * time.Millisecond)
		cancel()

		errs := <-done
		msg := errs.Error()

		if strings.Contains(msg, "sensitive-payload") || strings.Contains(msg, "marker-") {
			t.Fatalf("launch ctx error leaked secret payload: %s", msg)
		}

		if len(errs) == 0 {
			t.Fatal("expected cancellation error")
		}
	})

	t.Run("negative_default_false_includes_item_payload", func(t *testing.T) {
		_, errs := Map(t.Context(), items, func(_ context.Context, item secretItem) (string, error) {
			if item.Label == testMarkerOne {
				return "", sentinel
			}

			return "ok", nil
		})

		msg := errs.Error()
		if !strings.Contains(msg, testMarkerOne) || !strings.Contains(msg, testSensitiveOne) {
			t.Fatalf("expected default error to preserve raw item formatting, got: %s", msg)
		}
	})
}

func TestMap_InlineFastPath_ZeroGoroutines(t *testing.T) {
	t.Run("positive_single_item_zero_extra_goroutines", func(t *testing.T) {
		runtime.GC()

		before := runtime.NumGoroutine()

		var inside int

		results, errs := Map(t.Context(), []int{7}, func(_ context.Context, v int) (int, error) {
			inside = runtime.NumGoroutine()

			return v * 3, nil
		}, WithWaitOnCancel(true))
		if errs != nil {
			t.Fatalf("expected nil errs, got %v", errs)
		}

		if !reflect.DeepEqual(results, []int{21}) {
			t.Fatalf("unexpected results: %v", results)
		}

		if inside > before {
			t.Fatalf("expected 0 extra goroutines on inline path: before=%d inside=%d", before, inside)
		}
	})

	t.Run("positive_batch_size_one_zero_extra_goroutines_and_zero_values", func(t *testing.T) {
		runtime.GC()

		before := runtime.NumGoroutine()

		var (
			maxInside int
			seen      []int
		)

		results, errs := Map(t.Context(), []int{0, 1, 0, 2}, func(_ context.Context, v int) (int, error) {
			if cur := runtime.NumGoroutine(); cur > maxInside {
				maxInside = cur
			}

			seen = append(seen, v)

			return v, nil
		}, WithWaitOnCancel(true), WithBatchSize(1), WithRemoveZeroValues(false))
		if errs != nil {
			t.Fatalf("expected nil errs, got %v", errs)
		}

		if !reflect.DeepEqual(results, []int{0, 1, 0, 2}) {
			t.Fatalf("expected zero values preserved, got %v", results)
		}

		if !reflect.DeepEqual(seen, []int{0, 1, 0, 2}) {
			t.Fatalf("expected sequential order, got %v", seen)
		}

		if maxInside > before {
			t.Fatalf("expected 0 extra goroutines on BatchSize(1) inline path: before=%d maxInside=%d", before, maxInside)
		}
	})

	t.Run("negative_wait_on_cancel_false_uses_goroutine", func(t *testing.T) {
		var spawned atomic.Bool

		before := runtime.NumGoroutine()

		results, errs := Map(t.Context(), []int{1}, func(_ context.Context, v int) (int, error) {
			if runtime.NumGoroutine() > before {
				spawned.Store(true)
			}

			return v, nil
		})
		if errs != nil {
			t.Fatalf("expected nil errs, got %v", errs)
		}

		if !reflect.DeepEqual(results, []int{1}) {
			t.Fatalf("unexpected results: %v", results)
		}

		if !spawned.Load() {
			t.Fatal("expected WaitOnCancel(false) default to spawn worker goroutine")
		}
	})
}

func TestMap_InlineFastPath_ErrorsAndFallbacks(t *testing.T) {
	t.Run("positive_pre_canceled_ctx", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		var called atomic.Int32

		results, errs := Map(ctx, []int{1, 2}, func(_ context.Context, v int) (int, error) {
			called.Add(1)

			return v, nil
		}, WithWaitOnCancel(true), WithBatchSize(1))

		if called.Load() != 0 {
			t.Fatalf("expected callback not to run on pre-canceled ctx, called=%d", called.Load())
		}

		if !errors.Is(errs, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", errs)
		}

		if len(results) != 0 {
			t.Fatalf("expected empty results, got %v", results)
		}
	})

	t.Run("positive_item_error_with_fail_fast", func(t *testing.T) {
		errBoom := errors.New("boom")

		var callsFast int

		_, errsFast := Map(t.Context(), []int{1, 2, 3}, func(_ context.Context, v int) (int, error) {
			callsFast++

			if v == 1 {
				return 0, errBoom
			}

			return v, nil
		}, WithWaitOnCancel(true), WithBatchSize(1), WithFailFast(true))

		if callsFast != 1 {
			t.Fatalf("expected FailFast inline path to stop after first error, calls=%d", callsFast)
		}

		if !errors.Is(errsFast, errBoom) {
			t.Fatalf("expected errBoom, got %v", errsFast)
		}
	})

	t.Run("positive_item_error_without_fail_fast", func(t *testing.T) {
		errBoom := errors.New("boom")

		var callsAll int

		resultsAll, errsAll := Map(t.Context(), []int{1, 2, 3}, func(_ context.Context, v int) (int, error) {
			callsAll++

			if v == 1 {
				return 0, errBoom
			}

			return v, nil
		}, WithWaitOnCancel(true), WithBatchSize(1), WithFailFast(false))

		if callsAll != 3 {
			t.Fatalf("expected non-FailFast inline path to process all items, calls=%d", callsAll)
		}

		if len(errsAll) != 1 || !errors.Is(errsAll, errBoom) {
			t.Fatalf("expected 1 errBoom, got %v", errsAll)
		}

		if !reflect.DeepEqual(resultsAll, []int{2, 3}) {
			t.Fatalf("unexpected results: %v", resultsAll)
		}
	})

	t.Run("negative_writer_bypasses_inline_safely", func(t *testing.T) {
		var buf bytes.Buffer

		results, errs := Map(t.Context(), []int{1}, func(_ context.Context, v int) (int, error) {
			return v * 5, nil
		}, WithWaitOnCancel(true), WithWriter(&buf))
		if errs != nil {
			t.Fatalf("expected nil errs, got %v", errs)
		}

		if !reflect.DeepEqual(results, []int{5}) {
			t.Fatalf("unexpected results: %v", results)
		}

		if !strings.Contains(buf.String(), "5") {
			t.Fatalf("expected writer output, got %q", buf.String())
		}
	})
}

func TestMapM_WaitOnCancel_PositiveAndNegative(t *testing.T) {
	t.Run("positive_wait_on_cancel_true", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})

		var finished atomic.Bool

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan Errors, 1)

		go func() {
			_, errs := MapM(ctx, map[string]int{"k1": 1}, func(_ context.Context, _ string, v int) (int, error) {
				close(started)
				<-release
				finished.Store(true)

				return v, nil
			}, WithWaitOnCancel(true))
			done <- errs
		}()

		<-started
		cancel()

		select {
		case errs := <-done:
			t.Fatalf("MapM with WaitOnCancel(true) returned before worker finished: %v", errs)
		case <-time.After(60 * time.Millisecond):
		}

		close(release)

		select {
		case errs := <-done:
			if !finished.Load() {
				t.Fatal("expected MapM worker to finish before return")
			}

			if !errors.Is(errs, context.Canceled) {
				t.Fatalf("expected context.Canceled in errs, got %v", errs)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("MapM with WaitOnCancel(true) timed out after release")
		}
	})

	t.Run("negative_wait_on_cancel_false_returns_early", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})

		t.Cleanup(func() { close(release) })

		var finished atomic.Bool

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan Errors, 1)

		go func() {
			_, errs := MapM(ctx, map[string]int{"k1": 1}, func(_ context.Context, _ string, v int) (int, error) {
				close(started)
				<-release
				finished.Store(true)

				return v, nil
			})
			done <- errs
		}()

		<-started
		cancel()

		select {
		case errs := <-done:
			if finished.Load() {
				t.Fatal("expected default MapM to return before stuck worker finished")
			}

			if !errors.Is(errs, context.Canceled) {
				t.Fatalf("expected context.Canceled in errs, got %v", errs)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("default MapM did not return early")
		}
	})
}

func TestMapM_FailFast_PositiveAndNegative(t *testing.T) {
	errFail := errors.New("mapM fail")

	t.Run("positive_cancels_siblings_on_error", func(t *testing.T) {
		siblingStarted := make(chan struct{})

		var siblingCanceled atomic.Bool

		_, errs := MapM(
			t.Context(),
			map[string]int{testFailKey: 1, "wait": 2},
			func(ctx context.Context, k string, v int) (int, error) {
				if k == testFailKey {
					<-siblingStarted

					return 0, errFail
				}

				close(siblingStarted)

				select {
				case <-ctx.Done():
					siblingCanceled.Store(true)

					return 0, nil
				case <-time.After(2 * time.Second):
					return v, nil
				}
			},
			WithFailFast(true),
			WithWaitOnCancel(true),
			WithBatchSize(2),
		)

		if !siblingCanceled.Load() {
			t.Fatal("expected MapM sibling to observe FailFast cancellation")
		}

		if !errors.Is(errs, errFail) {
			t.Fatalf("expected errFail in errs, got %v", errs)
		}

		if errors.Is(errs, context.Canceled) {
			t.Fatalf("expected internal FailFast cancel not to surface as context.Canceled, got %v", errs)
		}
	})

	t.Run("positive_happy_path_succeeds", func(t *testing.T) {
		happyRes, happyErrs := MapM(
			t.Context(),
			map[string]int{"a": 1, "b": 2},
			func(_ context.Context, _ string, v int) (int, error) {
				return v * 2, nil
			},
			WithFailFast(true),
		)
		if happyErrs != nil || len(happyRes) != 2 {
			t.Fatalf("expected happy MapM with FailFast(true), got res=%v errs=%v", happyRes, happyErrs)
		}
	})

	t.Run("negative_default_false_lets_siblings_finish", func(t *testing.T) {
		var siblingDone atomic.Bool

		resNoFF, errsNoFF := MapM(
			t.Context(),
			map[string]int{testFailKey: 1, "ok": 2},
			func(ctx context.Context, k string, v int) (int, error) {
				if k == testFailKey {
					return 0, errFail
				}

				time.Sleep(40 * time.Millisecond)

				if ctx.Err() != nil {
					return 0, ctx.Err()
				}

				siblingDone.Store(true)

				return v, nil
			},
			WithBatchSize(2),
		)

		if !siblingDone.Load() {
			t.Fatal("expected MapM sibling to finish when FailFast is false")
		}

		if len(errsNoFF) != 1 || !reflect.DeepEqual(resNoFF, []int{2}) {
			t.Fatalf("unexpected MapM results=%v errs=%v", resNoFF, errsNoFF)
		}
	})
}

func TestMapM_RedactItemInError_PositiveAndNegative(t *testing.T) {
	sentinel := errors.New("mapM error")
	itemsMap := map[string]int{"secret-key-xyz": 1}

	t.Run("positive_redacts_worker_key", func(t *testing.T) {
		_, redactedErrs := MapM(t.Context(), itemsMap, func(_ context.Context, _ string, _ int) (int, error) {
			return 0, sentinel
		}, WithRedactItemInError(true))

		redactedMsg := redactedErrs.Error()
		if strings.Contains(redactedMsg, "secret-key-xyz") {
			t.Fatalf("MapM leaked key in redacted error: %s", redactedMsg)
		}

		if !strings.Contains(redactedMsg, "failed mapping, redacted key") {
			t.Fatalf("expected redacted key text, got: %s", redactedMsg)
		}

		if !errors.Is(redactedErrs, sentinel) {
			t.Fatal("expected errors.Is to succeed on redacted MapM error")
		}
	})

	t.Run("positive_redacts_timeout_key", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()

		_, timeoutErrs := MapM(
			ctx,
			map[string]int{"secret-k1": 1, "secret-k2": 2},
			func(_ context.Context, _ string, v int) (int, error) {
				time.Sleep(80 * time.Millisecond)

				return v, nil
			},
			WithBatchSize(1),
			WithRedactItemInError(true),
		)

		timeoutMsg := timeoutErrs.Error()
		if strings.Contains(timeoutMsg, "secret-k1") || strings.Contains(timeoutMsg, "secret-k2") {
			t.Fatalf("MapM timeout leaked secret key: %s", timeoutMsg)
		}

		if !strings.Contains(timeoutMsg, "context timeout before mapping redacted key") {
			t.Fatalf("expected redacted timeout key message, got: %s", timeoutMsg)
		}
	})

	t.Run("negative_default_false_preserves_key", func(t *testing.T) {
		_, rawErrs := MapM(t.Context(), itemsMap, func(_ context.Context, _ string, _ int) (int, error) {
			return 0, sentinel
		})

		if !strings.Contains(rawErrs.Error(), "secret-key-xyz") {
			t.Fatalf("expected default MapM error to include key, got: %s", rawErrs.Error())
		}
	})
}

func BenchmarkMap_SingleItem_Inline(b *testing.B) {
	items := []int{42}
	ctx := b.Context()
	fn := func(_ context.Context, v int) (int, error) {
		return v + 1, nil
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		res, errs := Map(ctx, items, fn, WithWaitOnCancel(true))
		if len(errs) != 0 || len(res) != 1 {
			b.Fatalf("unexpected result: res=%v errs=%v", res, errs)
		}
	}
}

func BenchmarkMap_SingleItem_Concurrent(b *testing.B) {
	items := []int{42}
	ctx := b.Context()
	fn := func(_ context.Context, v int) (int, error) {
		return v + 1, nil
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		res, errs := Map(ctx, items, fn)
		if len(errs) != 0 || len(res) != 1 {
			b.Fatalf("unexpected result: res=%v errs=%v", res, errs)
		}
	}
}
