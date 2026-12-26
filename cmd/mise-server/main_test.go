package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFinish(t *testing.T) {
	imports := make(chan error, 1)
	for _, shutdown := range []error{nil, context.DeadlineExceeded} {
		waited := false
		imports <- nil
		if err := finish(shutdown, func() { waited = true }, imports, time.Minute); !errors.Is(err, shutdown) || !waited || len(imports) != 0 {
			t.Errorf("after %v: %v, waited %v", shutdown, err, waited)
		}
	}
	stuck := make(chan struct{})
	defer close(stuck)
	if err := finish(context.DeadlineExceeded, func() { <-stuck }, imports, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stuck work: %v", err)
	}
}
