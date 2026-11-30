package main

import (
	"context"
	"sync"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci/github"
)

// lazyProvider builds the GitHub provider on first use, so the server starts
// without a token and a missing one is reported by the tool that needs it.
// Only a success is kept; a failure is retried on the next call, because the
// developer may fix the token while the server runs.
func lazyProvider() func(context.Context) (ci.Provider, error) {
	var (
		mu sync.Mutex
		p  ci.Provider
	)
	return func(ctx context.Context) (ci.Provider, error) {
		mu.Lock()
		defer mu.Unlock()
		if p != nil {
			return p, nil
		}
		token, err := github.Token(ctx)
		if err != nil {
			return nil, err
		}
		gp, err := github.New(token)
		if err != nil {
			return nil, err
		}
		p = gp
		return p, nil
	}
}
