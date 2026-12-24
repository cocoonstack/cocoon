package utils

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestForEach(t *testing.T) {
	tests := []struct {
		name    string
		ids     []string
		fail    map[string]bool
		wantOK  int
		wantErr int
	}{
		{"all succeed", []string{"a", "b", "c"}, nil, 3, 0},
		{"all fail", []string{"x", "y"}, map[string]bool{"x": true, "y": true}, 0, 2},
		{"partial failure", []string{"ok", "fail", "ok2"}, map[string]bool{"fail": true}, 2, 1},
		{"single id", []string{"only"}, nil, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ForEach(t.Context(), tt.ids, func(_ context.Context, id string) error {
				if tt.fail[id] {
					return fmt.Errorf("fail %s", id)
				}
				return nil
			})

			if len(result.Succeeded) != tt.wantOK {
				t.Errorf("succeeded: got %d, want %d", len(result.Succeeded), tt.wantOK)
			}
			if len(result.Errors) != tt.wantErr {
				t.Errorf("errors: got %d, want %d", len(result.Errors), tt.wantErr)
			}
			if (result.Err() != nil) != (tt.wantErr > 0) {
				t.Errorf("Err(): got %v, want non-nil=%v", result.Err(), tt.wantErr > 0)
			}
		})
	}
}

func TestForEachEmptyIDs(t *testing.T) {
	result := ForEach(t.Context(), nil, func(_ context.Context, _ string) error {
		t.Error("should not be called")
		return nil
	})

	if len(result.Succeeded) != 0 || len(result.Errors) != 0 {
		t.Errorf("expected empty result, got %+v", result)
	}
	if result.Err() != nil {
		t.Errorf("Err(): got %v, want nil", result.Err())
	}
}

func TestBatchResultErrNilForNoErrors(t *testing.T) {
	r := BatchResult[string]{Succeeded: []string{"a"}}
	if r.Err() != nil {
		t.Errorf("expected nil, got %v", r.Err())
	}
}

func TestForEachConcurrency(t *testing.T) {
	tests := []struct {
		name  string
		limit []int
		want  time.Duration
	}{
		{"unlimited", nil, time.Second},
		{"limited", []int{2}, 3 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				result := ForEach(t.Context(), []string{"a", "b", "c", "d", "e"}, func(context.Context, string) error {
					time.Sleep(time.Second)
					return nil
				}, tt.limit...)
				if len(result.Succeeded) != 5 {
					t.Errorf("succeeded: got %d, want 5", len(result.Succeeded))
				}
				if got := time.Since(start); got != tt.want {
					t.Errorf("five one-second items took %s, want %s", got, tt.want)
				}
			})
		})
	}
}

func TestForEachIntItems(t *testing.T) {
	result := ForEach(t.Context(), []int{1, 2, 3}, func(_ context.Context, n int) error {
		if n == 2 {
			return fmt.Errorf("bad number")
		}
		return nil
	})

	if len(result.Succeeded) != 2 {
		t.Errorf("succeeded: got %d, want 2", len(result.Succeeded))
	}
	if len(result.Errors) != 1 {
		t.Errorf("errors: got %d, want 1", len(result.Errors))
	}
}

func TestMapAllSucceed(t *testing.T) {
	results, err := Map(t.Context(), []int{1, 2, 3}, func(_ context.Context, _, n int) (string, error) {
		return fmt.Sprintf("v%d", n), nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"v1", "v2", "v3"}; !slices.Equal(results, want) {
		t.Errorf("got %v, want %v", results, want)
	}
}

func TestMapFailFast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		results, err := Map(t.Context(), []int{1, 2}, func(ctx context.Context, _, n int) (string, error) {
			if n == 2 {
				return "", fmt.Errorf("fail on %d", n)
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Error("the sibling of a failed item was not canceled")
			}
			return "", ctx.Err()
		})
		if err == nil || err.Error() != "fail on 2" {
			t.Fatalf("err = %v, want the first failure", err)
		}
		if results != nil {
			t.Errorf("expected nil results on error, got %v", results)
		}
	})
}

func TestMapEmpty(t *testing.T) {
	results, err := Map(t.Context(), []int{}, func(_ context.Context, _, _ int) (string, error) {
		t.Error("should not be called")
		return "", nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results != nil {
		t.Errorf("expected nil, got %v", results)
	}
}

func TestMapPreservesOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		results, err := Map(t.Context(), []int{10, 20, 30, 40, 50}, func(_ context.Context, _, n int) (int, error) {
			time.Sleep(time.Duration(50-n) * time.Millisecond)
			return n * 2, nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := []int{20, 40, 60, 80, 100}; !slices.Equal(results, want) {
			t.Errorf("got %v, want %v", results, want)
		}
	})
}

func TestMapWithConcurrencyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		results, err := Map(t.Context(), []int{1, 2, 3, 4, 5}, func(_ context.Context, _, n int) (int, error) {
			time.Sleep(time.Second)
			return n * 10, nil
		}, 2)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(results) != 5 {
			t.Errorf("results: got %d, want 5", len(results))
		}
		if got := time.Since(start); got != 3*time.Second {
			t.Errorf("five one-second items two at a time took %s, want 3s", got)
		}
	})
}

func TestMapIndexPassedCorrectly(t *testing.T) {
	items := []string{"a", "b", "c"}
	results, err := Map(t.Context(), items, func(_ context.Context, idx int, item string) (string, error) {
		return fmt.Sprintf("%d:%s", idx, item), nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"0:a", "1:b", "2:c"}; !slices.Equal(results, want) {
		t.Errorf("got %v, want %v", results, want)
	}
}
