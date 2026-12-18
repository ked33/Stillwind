package main

import (
	"context"
	"github.com/nsgo-dev/nsgo/core"
)

func callNativeHost(ctx context.Context, cx *core.Scope, method string, data any) (any, error) {
	type result struct {
		value any
		err   error
	}
	reply := make(chan result, 1)
	cx.Post(func() { cx.CallHost(method, data, func(value any, err error) { reply <- result{value, err} }) })
	select {
	case result := <-reply:
		return result.value, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
